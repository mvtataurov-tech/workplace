// Изоляция рабочего пространства агента: перед запуском изменения
// пользователя сохраняются в stash, работа выполняется в отдельной ветке
// agent/wip-<timestamp>. Успех → ветка сохраняется для ревью (RequiresReview:
// принять = merge в исходную ветку + pop stash, отменить = удалить ветку).
// Отмена/ошибка → автоматический откат: discard изменений, возврат на
// исходную ветку, удаление wip-ветки, восстановление stash.
//
// Все шаги отката выполняются best-effort независимо друг от друга, чтобы
// сбой одного не блокировал остальные и не оставлял пользователя на
// неправильной ветке; ошибки пишутся в лог и событие workspace_error.
package web

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mvtataurov-tech/workplace/internal/app/agent"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/git"
)

// agentStashMessage — сообщение stash с изменениями пользователя.
const agentStashMessage = "workplace-agent-autostash"

// errWorkspaceBusy — другая сессия уже владеет изолированным workspace
// (выполняется или ожидает ревью). Маппится обработчиком в 409.
var errWorkspaceBusy = errors.New("workspace занят другой сессией агента")

// agentWorkspace — состояние изоляции одной сессии.
type agentWorkspace struct {
	originalBranch string // ветка пользователя до запуска
	branch         string // agent/wip-<timestamp>
	stashRef       string // OID stash; "" — изменений пользователя не было
	requiresReview bool   // успех: ждёт решения «принять/отменить»
	reviewStatus   string // accepted | discarded | rolled_back
}

// SetGitManager включает изоляцию рабочего пространства при запуске агента.
// nil — изоляция выключена (агент работает как прежде).
func (s *AgentService) SetGitManager(g *git.GitManager) { s.git = g }

// beginWorkspace готовит изоляцию до старта агента. Возвращает ошибку только
// если workspace занят другой сессией; прочие сбои (не git-репозиторий, нет
// коммитов, ошибка stash/ветки) отключают изоляцию с предупреждением в лог —
// агент запускается как обычно, пользователь не блокируется.
func (s *AgentService) beginWorkspace(sess *webAgentSession) error {
	if s.git == nil || !s.git.IsRepo() || !s.git.HasCommits() {
		return nil
	}
	s.wsMu.Lock()
	defer s.wsMu.Unlock()
	if s.activeWS != "" {
		return fmt.Errorf("%w: %s — завершите ревью предыдущего запуска", errWorkspaceBusy, s.activeWS)
	}
	original, err := s.git.GetCurrentBranch()
	if err != nil {
		s.log.Warn("agent: изоляция отключена — не удалось определить ветку", "error", err)
		return nil
	}
	if original == "HEAD" {
		// Detached HEAD: вернуться «на ветку HEAD» нельзя — пользователь
		// остался бы на агентской ветке.
		s.log.Warn("agent: изоляция отключена — HEAD не привязан к ветке")
		return nil
	}
	if strings.HasPrefix(original, "agent/wip-") {
		// Осиротевшая ветка прошлого сбоя: не плодим новые поверх неё.
		s.log.Warn("agent: изоляция отключена — текущая ветка уже агентская", "branch", original)
		return nil
	}
	stashRef, err := s.git.StashPush(agentStashMessage)
	if err != nil {
		s.log.Warn("agent: изоляция отключена — stash не удался", "error", err)
		return nil
	}
	branch := "agent/wip-" + time.Now().UTC().Format("20060102-150405.000")
	if err := s.git.CreateBranch(branch); err != nil {
		s.log.Warn("agent: изоляция отключена — ветка не создана", "error", err)
		if stashRef != "" {
			if perr := s.git.StashPop(stashRef); perr != nil {
				s.log.Error("agent: возврат stash после сбоя создания ветки", "error", perr)
			}
		}
		return nil
	}
	sess.mu.Lock()
	sess.workspace = &agentWorkspace{originalBranch: original, branch: branch, stashRef: stashRef}
	sess.mu.Unlock()
	s.activeWS = sess.id
	s.log.Info("agent: workspace изолирован",
		"session", sess.id, "branch", branch, "original", original, "stash", stashRef != "")
	return nil
}

// finalizeWorkspace вызывается после agent.Run, до фиксации статуса сессии.
// Успех: коммит изменений агента в wip-ветку и возврат на исходную ветку
// (дерево чистое, пользователь не остаётся на агентской ветке); ветка и
// stash сохраняются до решения пользователя. Отмена/ошибка: полный откат.
func (s *AgentService) finalizeWorkspace(sess *webAgentSession, runErr error) {
	sess.mu.Lock()
	ws := sess.workspace
	sess.mu.Unlock()
	if ws == nil {
		return
	}
	if runErr != nil {
		s.rollbackWorkspace(sess, ws)
		return
	}
	if err := s.git.CommitAll("workplace: агент " + sess.id); err != nil && !errors.Is(err, git.ErrNothingToCommit) {
		s.log.Error("agent: коммит изменений в агентскую ветку", "error", err)
		s.rollbackWorkspace(sess, ws)
		s.emitWorkspaceError(sess, "не удалось закоммитить изменения агента: "+err.Error())
		return
	}
	if err := s.git.Checkout(ws.originalBranch); err != nil {
		s.log.Error("agent: возврат на исходную ветку", "branch", ws.originalBranch, "error", err)
		s.rollbackWorkspace(sess, ws)
		s.emitWorkspaceError(sess, "не удалось вернуться на ветку "+ws.originalBranch+": "+err.Error())
		return
	}
	if changed, err := s.git.HasNewCommits(ws.originalBranch, ws.branch); err == nil && !changed {
		// Ревьюить нечего: не держим изменения пользователя в stash.
		s.closeUnchangedWorkspace(sess, ws)
		return
	}
	sess.mu.Lock()
	ws.requiresReview = true
	sess.mu.Unlock()
	s.log.Info("agent: изменения готовы к ревью", "session", sess.id, "branch", ws.branch)
}

// closeUnchangedWorkspace убирает изоляцию после запуска без изменений:
// удаляет пустую wip-ветку и сразу возвращает stash пользователя.
func (s *AgentService) closeUnchangedWorkspace(sess *webAgentSession, ws *agentWorkspace) {
	if err := s.git.DeleteBranch(ws.branch, false); err != nil {
		s.log.Warn("agent: пустая ветка не удалена", "branch", ws.branch, "error", err)
	}
	if ws.stashRef != "" {
		if err := s.git.StashPop(ws.stashRef); err != nil {
			s.log.Error("agent: восстановление stash", "error", err)
			s.emitWorkspaceError(sess, "изменения не восстановлены, они сохранены в git stash: "+err.Error())
		}
	}
	sess.mu.Lock()
	ws.reviewStatus = "no_changes"
	sess.mu.Unlock()
	s.releaseWorkspace(sess.id)
}

// rollbackWorkspace откатывает изоляцию: discard изменений агента, возврат
// на исходную ветку, удаление wip-ветки, восстановление stash. Шаги
// независимы (best-effort): сбой одного не пропускает остальные.
func (s *AgentService) rollbackWorkspace(sess *webAgentSession, ws *agentWorkspace) {
	var errs []string
	step := func(name string, err error) {
		if err != nil {
			s.log.Error("agent: откат workspace", "step", name, "error", err)
			errs = append(errs, name+": "+err.Error())
		}
	}
	step("discard", s.git.DiscardAll())
	step("checkout", s.git.Checkout(ws.originalBranch))
	step("delete-branch", s.git.DeleteBranch(ws.branch, true))
	if ws.stashRef != "" {
		step("stash-pop", s.git.StashPop(ws.stashRef))
	}
	sess.mu.Lock()
	ws.requiresReview = false
	ws.reviewStatus = "rolled_back"
	sess.mu.Unlock()
	s.releaseWorkspace(sess.id)
	if len(errs) > 0 {
		s.emitWorkspaceError(sess, "откат workspace завершён с ошибками: "+strings.Join(errs, "; "))
	}
}

func (s *AgentService) emitWorkspaceError(sess *webAgentSession, msg string) {
	sess.emit(AgentStreamEvent{Type: "workspace_error", Data: map[string]any{"message": msg}})
}

// releaseWorkspace освобождает workspace для следующих запусков.
func (s *AgentService) releaseWorkspace(id string) {
	s.wsMu.Lock()
	if s.activeWS == id {
		s.activeWS = ""
	}
	s.wsMu.Unlock()
}

// reviewWorkspace — общая проверка решения по ревью. Вызывать под wsMu.
func (s *AgentService) reviewWorkspace(id string) (*webAgentSession, *agentWorkspace, error) {
	sess, ok := s.Get(id)
	if !ok {
		return nil, nil, errors.New("сессия агента не найдена")
	}
	sess.mu.Lock()
	ws := sess.workspace
	status := sess.status
	sess.mu.Unlock()
	if ws == nil || !ws.requiresReview || status != agent.SessionStatusCompleted {
		return nil, nil, errors.New("сессия не ожидает ревью изменений")
	}
	return sess, ws, nil
}

// AcceptWorkspace принимает изменения агента: merge wip-ветки в исходную,
// удаление ветки, восстановление stash пользователя. При конфликте слияние
// отменяется, состояние сохраняется для повторного решения.
func (s *AgentService) AcceptWorkspace(id string) error {
	s.wsMu.Lock()
	defer s.wsMu.Unlock()
	sess, ws, err := s.reviewWorkspace(id)
	if err != nil {
		return err
	}
	if err := s.git.Checkout(ws.originalBranch); err != nil {
		return fmt.Errorf("возврат на ветку %s: %w", ws.originalBranch, err)
	}
	if err := s.git.Merge(ws.branch); err != nil {
		_ = s.git.MergeAbort()
		return fmt.Errorf("конфликт слияния %s — слияние отменено, изменения сохранены в ветке %s: %w",
			ws.branch, ws.branch, err)
	}
	var warns []string
	if err := s.git.DeleteBranch(ws.branch, false); err != nil {
		warns = append(warns, "ветка не удалена: "+err.Error())
	}
	if ws.stashRef != "" {
		if err := s.git.StashPop(ws.stashRef); err != nil {
			warns = append(warns, "stash не восстановлен: "+err.Error())
		}
	}
	sess.mu.Lock()
	ws.requiresReview = false
	ws.reviewStatus = "accepted"
	sess.mu.Unlock()
	s.activeWS = "" // wsMu уже удерживается
	sess.emit(AgentStreamEvent{Type: "workspace_accepted", Data: map[string]any{
		"branch": ws.originalBranch, "warnings": warns,
	}})
	s.log.Info("agent: изменения приняты", "session", id, "branch", ws.originalBranch)
	return nil
}

// DiscardWorkspace отменяет изменения агента: удаляет wip-ветку (форс,
// неслитая) и восстанавливает stash пользователя. Исходная ветка уже
// активна и дерево чисто (возврат выполнен при завершении сессии).
func (s *AgentService) DiscardWorkspace(id string) error {
	s.wsMu.Lock()
	defer s.wsMu.Unlock()
	sess, ws, err := s.reviewWorkspace(id)
	if err != nil {
		return err
	}
	var warns []string
	if err := s.git.DeleteBranch(ws.branch, true); err != nil {
		warns = append(warns, "ветка не удалена: "+err.Error())
	}
	if ws.stashRef != "" {
		if err := s.git.StashPop(ws.stashRef); err != nil {
			warns = append(warns, "stash не восстановлен: "+err.Error())
		}
	}
	sess.mu.Lock()
	ws.requiresReview = false
	ws.reviewStatus = "discarded"
	sess.mu.Unlock()
	s.activeWS = "" // wsMu уже удерживается
	sess.emit(AgentStreamEvent{Type: "workspace_discarded", Data: map[string]any{
		"branch": ws.originalBranch, "warnings": warns,
	}})
	s.log.Info("agent: изменения отменены", "session", id, "branch", ws.branch)
	return nil
}
