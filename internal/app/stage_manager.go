// Package app содержит прикладной слой приложения workplace:
// Stage Manager — логику переходов между этапами разработки
// и утверждения этапов (интеграция Artifact Store + Git Manager).
package app

import (
	"errors"
	"fmt"
	"path/filepath"
	"sync"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// DefaultArtifactsDir — папка с артефактами по умолчанию
// (используется для путей файлов в git-коммите).
const DefaultArtifactsDir = ".workplace"

// artifactStorer — необходимый StageManager набор методов ArtifactStore.
// storage.FileStore его удовлетворяет структурно.
type artifactStorer interface {
	UpdateStatus(id string, status domain.Status) error
	ListByStage(stage domain.Stage) ([]*domain.Artifact, error)
}

// gitCommitter — необходимый StageManager набор методов GitProvider.
// git.GitManager его удовлетворяет структурно.
type gitCommitter interface {
	Commit(message string, files []string) error
}

// StageManager управляет этапами жизненного цикла:
//
//	Epic → Requirements → Architecture → Features → Stories → Implementation → Build
//
// Статусы этапов: Draft → Review → Approved. Переход на следующий этап
// возможен только когда текущий Approved; при утверждении этапа его
// артефакты помечаются Approved в хранилище и фиксируются git-коммитом.
type StageManager struct {
	mu           sync.RWMutex // защищает current и statuses (менеджер используют TUI и веб)
	store        artifactStorer
	git          gitCommitter
	current      domain.Stage                                           // текущий этап
	statuses     map[domain.Stage]domain.Status                         // статусы всех этапов
	artifactsDir string                                                 // папка артефактов (для git)
	approvalHook func(stage domain.Stage, artifacts []*domain.Artifact) // см. SetApprovalHook
}

// NewStageManager создаёт Stage Manager: все этапы начинаются со статуса Draft,
// текущий — первый (Epic).
func NewStageManager(store artifactStorer, git gitCommitter) *StageManager {
	m := &StageManager{
		store:        store,
		git:          git,
		current:      domain.AllStages[0],
		statuses:     make(map[domain.Stage]domain.Status, len(domain.AllStages)),
		artifactsDir: DefaultArtifactsDir,
	}
	for _, stage := range domain.AllStages {
		m.statuses[stage] = domain.Draft
	}
	return m
}

// SetApprovalHook задаёт обработчик, который вызывается при утверждении
// этапа после смены статусов артефактов и до git-коммита — он может
// дополнить артефакты (например, ссылкой на задачу Jira), и изменения
// попадут в тот же коммит. Обработчик не возвращает ошибку: сбой внешней
// системы не должен блокировать утверждение; он обрабатывает его сам.
// Вызывается под блокировкой менеджера — обработчик не должен обращаться
// к менеджеру.
func (m *StageManager) SetApprovalHook(h func(stage domain.Stage, artifacts []*domain.Artifact)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.approvalHook = h
}

// SetArtifactsDir задаёт папку с артефактами (пути файлов для git-коммита).
func (m *StageManager) SetArtifactsDir(dir string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if dir != "" {
		m.artifactsDir = dir
	}
}

// GetCurrentStage возвращает текущий этап.
func (m *StageManager) GetCurrentStage() domain.Stage {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.current
}

// GetStageStatus возвращает статус этапа (Draft по умолчанию).
func (m *StageManager) GetStageStatus(stage domain.Stage) domain.Status {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.stageStatus(stage)
}

// stageStatus — GetStageStatus без блокировки (вызывается под m.mu).
func (m *StageManager) stageStatus(stage domain.Stage) domain.Status {
	if s, ok := m.statuses[stage]; ok {
		return s
	}
	return domain.Draft
}

// Statuses возвращает статусы всех этапов в порядке AllStages —
// удобно для отрисовки сайдбара.
func (m *StageManager) Statuses() []domain.Status {
	m.mu.RLock()
	defer m.mu.RUnlock()
	result := make([]domain.Status, 0, len(domain.AllStages))
	for _, stage := range domain.AllStages {
		result = append(result, m.stageStatus(stage))
	}
	return result
}

// CanTransition проверяет возможность структурного перехода между этапами:
//
//   - этапы должны быть соседними (пропустить этап нельзя);
//   - прямой переход разрешён только если исходный этап Approved;
//   - обратный переход (возврат к предыдущему) разрешён всегда.
func (m *StageManager) CanTransition(from, to domain.Stage) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	fi, ti := stageIndex(from), stageIndex(to)
	if fi < 0 || ti < 0 {
		return false // неизвестный этап
	}

	diff := ti - fi
	if diff != 1 && diff != -1 {
		return false // пропуск этапа — запрещён
	}

	// Прямой переход — только с утверждённого этапа.
	if diff == 1 && m.stageStatus(from) != domain.Approved {
		return false
	}
	return true
}

// Transition устанавливает статус этапа. Если утверждается (Approved)
// ТЕКУЩИЙ этап — выполняются побочные эффекты:
//
//  1. Все артефакты этапа помечаются Approved в ArtifactStore.
//  2. Делается git-коммит «Approve <stage>» с файлами артефактов.
//  3. Текущий этап переключается на следующий (последний остаётся).
//
// При сбое хранилища или git статус этапа откатывается к прежнему:
// этап не остаётся «утверждённым» без коммита.
func (m *StageManager) Transition(stage domain.Stage, status domain.Status) error {
	if stageIndex(stage) < 0 {
		return fmt.Errorf("app: неизвестный этап %q", stage)
	}
	if !domain.IsValidStatus(status) {
		return fmt.Errorf("app: неизвестный статус этапа %q", status)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	previous := m.stageStatus(stage)
	m.statuses[stage] = status

	// Утверждение текущего этапа — коммит и продвижение вперёд.
	if status == domain.Approved && stage == m.current {
		if err := m.approveStage(stage); err != nil {
			m.statuses[stage] = previous // откат: этап не утверждён
			return err
		}
	}
	return nil
}

// approveStage выполняет побочные эффекты утверждения этапа:
// статусы артефактов в хранилище, git-коммит и переход на следующий этап.
func (m *StageManager) approveStage(stage domain.Stage) error {
	// 1. Утверждаем все артефакты этапа в хранилище.
	artifacts, err := m.store.ListByStage(stage)
	if err != nil {
		return fmt.Errorf("app: чтение артефактов этапа %q: %w", stage, err)
	}

	files := make([]string, 0, len(artifacts))
	for _, a := range artifacts {
		if err := m.store.UpdateStatus(a.ID, domain.Approved); err != nil {
			return fmt.Errorf("app: утверждение артефакта %q: %w", a.ID, err)
		}
		// Путь к файлу артефакта для git-коммита.
		files = append(files, filepath.Join(m.artifactsDir, a.ID+".md"))
	}

	if m.approvalHook != nil {
		m.approvalHook(stage, artifacts)
	}

	// 2. Git-коммит «Approve <stage>» с файлами артефактов.
	message := fmt.Sprintf("Approve %s", stage)
	// «Нечего коммитить» — не сбой: этап без артефактов или с уже
	// зафиксированными файлами утверждается без нового коммита.
	if err := m.git.Commit(message, files); err != nil && !errors.Is(err, domain.ErrNothingToCommit) {
		return fmt.Errorf("app: git commit %q: %w", message, err)
	}

	// 3. Продвигаемся на следующий этап (последний остаётся текущим).
	if idx := stageIndex(stage); idx < len(domain.AllStages)-1 {
		m.current = domain.AllStages[idx+1]
	}
	return nil
}

// stageIndex возвращает индекс этапа в AllStages (-1, если неизвестен).
func stageIndex(s domain.Stage) int {
	for i, stage := range domain.AllStages {
		if stage == s {
			return i
		}
	}
	return -1
}
