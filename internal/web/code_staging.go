// Staging-зона кода и панель Review (Monaco Editor): двухэтапная
// генерация через app.CodeGenerator.
//
//	POST /api/code/generate        — GenerateAndStage: LLM → staging-зона
//	                                 (.workplace/staging/) + событие code_ready.
//	GET  /api/code/staging         — pending-файлы и их содержимое.
//	PUT  /api/code/staging/:path   — правка пользователя в staging-файл.
//	POST /api/code/commit          — CommitPending: применение + git-коммит.
//	POST /api/code/discard         — отбросить pending-набор.
//
// Команда чата «/generate <story_id>» выполняет GenerateAndStage и
// отвечает тем же SSE-потоком, что и чат; событие code_ready (Hub) открывает
// панель Review у всех подписчиков, code_committed/code_discarded её закрывают.
package web

import (
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/mvtataurov-tech/workplace/internal/app"
)

// cmdGenerate — команда чата двухэтапной генерации.
const cmdGenerate = "/generate"

type codeGenerateRequest struct {
	StoryID string `json:"story_id"`
}

type stagedUpdateRequest struct {
	Content string `json:"content"`
}

// registerCodeRoutes регистрирует маршруты /api/code/*. Маршруты
// регистрируются всегда: при отсутствии генератора отвечают 501 (тот же
// паттерн, что у Tasks и CI).
func (s *Server) registerCodeRoutes() {
	s.route("GET", "/api/code/staging", s.handleStagingList)
	s.route("POST", "/api/code/generate", s.handleCodeGenerate)
	s.route("POST", "/api/code/commit", s.handleCodeCommit)
	s.route("POST", "/api/code/discard", s.handleCodeDiscard)
	// Префикс: PUT /api/code/staging/<filepath>.
	s.mux.HandleFunc("/api/code/staging/", s.handleStagingFile)
}

// requireCodeGen — проверка «генератор подключён» (иначе 501).
func (s *Server) requireCodeGen(w http.ResponseWriter) bool {
	if s.code == nil {
		writeError(w, http.StatusNotImplemented, "генератор кода не подключён")
		return false
	}
	return true
}

// stagingSnapshot — состояние staging-зоны для ответа REST.
func stagingSnapshot(gen *app.CodeGenerator, files []app.StagedFile) map[string]any {
	if files == nil {
		files = []app.StagedFile{}
	}
	out := map[string]any{"pending": len(files) > 0, "files": files}
	if p := gen.Pending(); p != nil {
		out["story_id"] = p.StoryID
		out["created_at"] = p.CreatedAt
	}
	return out
}

// publishCodeReady рассылает событие code_ready — панель Review во
// вкладках сессии открывается и подхватывает pending-набор.
func (s *Server) publishCodeReady(r *http.Request, storyID string, files []app.StagedFile, source string) {
	paths := make([]string, 0, len(files))
	for _, f := range files {
		paths = append(paths, f.Path)
	}
	s.hub.Publish(Event{Type: "code_ready", SessionID: sessionCtxID(r), Data: map[string]any{
		"story_id": storyID,
		"files":    paths,
		"source":   source, // "api" — REST, "chat" — команда чата (пузырь уже в потоке)
	}})
}

// handleStagingList — GET /api/code/staging: pending-файлы и содержимое.
func (s *Server) handleStagingList(w http.ResponseWriter, _ *http.Request) {
	if !s.requireCodeGen(w) {
		return
	}
	files, err := s.code.StagedFiles()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, stagingSnapshot(s.code, files))
}

// handleCodeGenerate — POST /api/code/generate {story_id}: первый этап
// генерации (GenerateAndStage) + событие code_ready.
func (s *Server) handleCodeGenerate(w http.ResponseWriter, r *http.Request) {
	if !s.requireCodeGen(w) {
		return
	}
	var req codeGenerateRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	storyID := strings.TrimSpace(req.StoryID)
	if storyID == "" {
		writeError(w, http.StatusBadRequest, "укажите story_id")
		return
	}

	files, err := s.code.GenerateAndStage(storyID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	s.publishCodeReady(r, storyID, files, "api")
	writeJSON(w, http.StatusOK, stagingSnapshot(s.code, files))
}

// handleStagingFile — PUT /api/code/staging/<filepath>: правка файла
// пользователем. Защита от path traversal — два уровня: лексическая
// проверка пути из URL (включая encoded-слэш/точку, которые ServeMux
// мог бы «схлопнуть») и safeJoin + membership-проверка в app-слое.
func (s *Server) handleStagingFile(w http.ResponseWriter, r *http.Request) {
	if !s.requireCodeGen(w) {
		return
	}
	if r.Method != http.MethodPut {
		w.Header().Set("Allow", "PUT")
		writeError(w, http.StatusMethodNotAllowed, "метод не поддерживается")
		return
	}

	// Encoded «/» и «.» в пути спрятали бы «..» от Clean: отклоняем.
	esc := strings.ToLower(r.URL.EscapedPath())
	if strings.Contains(esc, "%2f") || strings.Contains(esc, "%2e") {
		writeError(w, http.StatusBadRequest, "небезопасный путь файла")
		return
	}

	rel := strings.TrimPrefix(r.URL.Path, "/api/code/staging/")
	if err := validateStagingRelPath(rel); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	var req stagedUpdateRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if err := s.code.UpdateStagedFile(rel, req.Content); err != nil {
		switch {
		case errors.Is(err, app.ErrNoPending), errors.Is(err, app.ErrStagedFileNotFound):
			writeError(w, http.StatusNotFound, err.Error())
		default:
			writeError(w, http.StatusInternalServerError, err.Error())
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleCodeCommit — POST /api/code/commit: CommitPending (применение
// staging-файлов + git-коммит) и событие code_committed.
func (s *Server) handleCodeCommit(w http.ResponseWriter, r *http.Request) {
	if !s.requireCodeGen(w) {
		return
	}
	pending := s.code.Pending()
	if pending == nil {
		writeError(w, http.StatusConflict, "нет pending-файлов: сначала сгенерируйте код")
		return
	}

	rels, err := s.code.CommitPending()
	if errors.Is(err, app.ErrNoPending) {
		writeError(w, http.StatusConflict, "нет pending-файлов: сначала сгенерируйте код")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	message := app.GeneratedCommitMessage(pending.StoryID)
	s.hub.Publish(Event{Type: "code_committed", SessionID: sessionCtxID(r), Data: map[string]any{
		"story_id": pending.StoryID,
		"files":    rels,
		"message":  message,
	}})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "committed": rels, "message": message})
}

// handleCodeDiscard — POST /api/code/discard: отбросить pending-набор.
func (s *Server) handleCodeDiscard(w http.ResponseWriter, r *http.Request) {
	if !s.requireCodeGen(w) {
		return
	}
	if s.code.Pending() == nil {
		writeError(w, http.StatusConflict, "нечего отбрасывать: staging пуст")
		return
	}
	if err := s.code.DiscardPending(); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.hub.Publish(Event{Type: "code_discarded", SessionID: sessionCtxID(r), Data: map[string]any{}})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// validateStagingRelPath — относительный путь staging-файла из URL:
// пустой путь, абсолютный путь, ведущий слэш, бэкслэш и пустые/./..-сегменты
// отклоняются (первый уровень защиты; второй — safeJoin в app-слое).
func validateStagingRelPath(rel string) error {
	if rel == "" {
		return errors.New("пустой путь файла")
	}
	if filepath.IsAbs(rel) || strings.HasPrefix(rel, "/") || strings.Contains(rel, "\\") {
		return fmt.Errorf("небезопасный путь файла %q", rel)
	}
	for _, seg := range strings.Split(filepath.ToSlash(rel), "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("небезопасный путь файла %q", rel)
		}
	}
	return nil
}

// codeGenerateCommand распознаёт команду чата «/generate <story_id>».
// Без аргумента командой не считается — это обычное сообщение чата.
func codeGenerateCommand(text string) (string, bool) {
	fields := strings.Fields(text)
	if len(fields) == 0 || !strings.EqualFold(fields[0], cmdGenerate) {
		return "", false
	}
	storyID := strings.TrimSpace(strings.TrimPrefix(text, fields[0]))
	if storyID == "" {
		return "", false
	}
	return storyID, true
}

// serveCodeGenerateCommand отвечает на «/generate <story_id>» тем же
// SSE-потоком, что и чат: start → (GenerateAndStage) → token с предложением
// открыть панель Review → done. Событие code_ready (source "chat")
// параллельно открывает панель у подписчиков /api/events.
func (s *Server) serveCodeGenerateCommand(w http.ResponseWriter, f http.Flusher, r *http.Request, storyID string) {
	started := time.Now()

	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	s.mu.Lock()
	model, maxTokens := s.effectiveLocked().Model, s.cfg.MaxTokens
	s.mu.Unlock()
	if !sse(w, f, "start", map[string]any{"model": model, "maxTokens": maxTokens, "command": cmdGenerate}) {
		return
	}

	files, err := s.code.GenerateAndStage(storyID)
	if err != nil {
		sse(w, f, "error", map[string]any{"message": err.Error()})
		return
	}

	s.publishCodeReady(r, storyID, files, "chat")

	text := fmt.Sprintf("Код сгенерирован для истории %q (%d файл(ов)). "+
		"Откройте панель Review для проверки и редактирования перед коммитом.", storyID, len(files))
	if !sse(w, f, "token", map[string]string{"t": text}) {
		return
	}
	sse(w, f, "done", doneEvent(0, true, started))
}
