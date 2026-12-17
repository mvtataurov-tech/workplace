package app

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// =====================================================================
// Мок-реализации ArtifactStore и GitProvider.
// =====================================================================

// mockStore — мок хранилища артефактов: записывает вызовы UpdateStatus.
type mockStore struct {
	artifacts       map[domain.Stage][]*domain.Artifact // что возвращает ListByStage
	updatedIDs      []string                            // журнал UpdateStatus: ID
	updatedStatuses []domain.Status                     // журнал UpdateStatus: статусы
}

func (m *mockStore) ListByStage(stage domain.Stage) ([]*domain.Artifact, error) {
	return m.artifacts[stage], nil
}

func (m *mockStore) UpdateStatus(id string, status domain.Status) error {
	m.updatedIDs = append(m.updatedIDs, id)
	m.updatedStatuses = append(m.updatedStatuses, status)
	return nil
}

// mockGit — мок git-менеджера: записывает коммиты.
type mockGit struct {
	commits []string   // журнал сообщений коммитов
	files   [][]string // журнал файлов каждого коммита
}

func (m *mockGit) Commit(message string, files []string) error {
	m.commits = append(m.commits, message)
	m.files = append(m.files, files)
	return nil
}

// newTestManager — стандартный менеджер с эпиком в хранилище.
func newTestManager() (*StageManager, *mockStore, *mockGit) {
	store := &mockStore{
		artifacts: map[domain.Stage][]*domain.Artifact{
			domain.StageEpic: {
				{ID: "epic_001", Type: domain.Epic, Title: "Эпик 1", Status: domain.Review},
			},
		},
	}
	g := &mockGit{}
	return NewStageManager(store, g), store, g
}

// =====================================================================
// Тесты переходов.
// =====================================================================

func TestStageTransition(t *testing.T) {
	manager, store, g := newTestManager()

	err := manager.Transition(domain.StageEpic, domain.Approved)
	assert.NoError(t, err)

	// Текущий этап продвинулся на следующий.
	assert.Equal(t, domain.StageRequirements, manager.GetCurrentStage())

	// Артефакты этапа утверждены в хранилище.
	assert.Equal(t, []string{"epic_001"}, store.updatedIDs)
	require.Len(t, store.updatedStatuses, 1)
	assert.Equal(t, domain.Approved, store.updatedStatuses[0])

	// Git-коммит «Approve epic» с файлами артефактов.
	require.Len(t, g.commits, 1)
	assert.Equal(t, "Approve epic", g.commits[0])
	assert.Equal(t, []string{".workplace/epic_001.md"}, g.files[0])
}

func TestCannotSkipStages(t *testing.T) {
	manager, _, _ := newTestManager()

	// Epic → Architecture — пропуск этапа запрещён.
	canTransition := manager.CanTransition(domain.StageEpic, domain.StageArchitecture)
	assert.False(t, canTransition)
}

func TestCanTransitionForwardRequiresApproval(t *testing.T) {
	manager, _, _ := newTestManager()

	// Соседний переход Epic → Requirements, но Epic ещё не Approved.
	assert.False(t, manager.CanTransition(domain.StageEpic, domain.StageRequirements))

	// Утверждаем эпик — прямой переход становится возможен.
	require.NoError(t, manager.Transition(domain.StageEpic, domain.Approved))
	assert.True(t, manager.CanTransition(domain.StageEpic, domain.StageRequirements))
}

func TestBackwardTransitionAllowed(t *testing.T) {
	manager, _, _ := newTestManager()

	// Возврат к предыдущему этапу разрешён всегда.
	require.NoError(t, manager.Transition(domain.StageEpic, domain.Approved))
	assert.True(t, manager.CanTransition(domain.StageRequirements, domain.StageEpic))
}

func TestReviewDoesNotAdvanceStage(t *testing.T) {
	manager, _, g := newTestManager()

	// Review — не Approved: этап не продвигается и коммита нет.
	require.NoError(t, manager.Transition(domain.StageEpic, domain.Review))

	assert.Equal(t, domain.Review, manager.GetStageStatus(domain.StageEpic))
	assert.Equal(t, domain.StageEpic, manager.GetCurrentStage()) // всё ещё Epic
	assert.Empty(t, g.commits)                                    // коммита нет
}

func TestApproveAllStagesSequentially(t *testing.T) {
	manager, _, _ := newTestManager()

	// Последовательно утверждаем все этапы.
	for _, stage := range domain.AllStages {
		require.NoError(t, manager.Transition(stage, domain.Approved))
	}

	// После утверждения последнего этапа текущий остаётся Build.
	assert.Equal(t, domain.StageBuild, manager.GetCurrentStage())
	assert.Equal(t, domain.Approved, manager.GetStageStatus(domain.StageBuild))
}

func TestTransitionInvalidArgs(t *testing.T) {
	manager, _, _ := newTestManager()

	// Неизвестный этап.
	assert.Error(t, manager.Transition(domain.Stage("bogus"), domain.Approved))
	// Неизвестный статус.
	assert.Error(t, manager.Transition(domain.StageEpic, domain.Status("weird")))
}

func TestStatusesForSidebar(t *testing.T) {
	manager, _, _ := newTestManager()

	require.NoError(t, manager.Transition(domain.StageEpic, domain.Review))

	statuses := manager.Statuses()
	require.Len(t, statuses, len(domain.AllStages))
	assert.Equal(t, domain.Review, statuses[0]) // Epic
	assert.Equal(t, domain.Draft, statuses[1])  // Requirements
}
