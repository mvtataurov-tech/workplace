// Тесты StageManager на моках testify (internal/app/mocks): таблица
// структурных переходов, побочные эффекты утверждения этапа, откат статуса
// при сбоях хранилища и git, потокобезопасность.
package app

import (
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/app/mocks"
	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/testutil"
)

// newMockedManager создаёт менеджер на моках хранилища и git.
func newMockedManager() (*StageManager, *mocks.MockArtifactStore, *mocks.MockGitProvider) {
	store, g := new(mocks.MockArtifactStore), new(mocks.MockGitProvider)
	return NewStageManager(store, g), store, g
}

// TestStageManager_CanTransition_Table — все классы переходов: соседние,
// пропуск, назад, на себя, неизвестные этапы, требование утверждения.
func TestStageManager_CanTransition_Table(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		approved []domain.Stage // этапы, утверждённые заранее
		from, to domain.Stage
		want     bool
	}{
		{"вперёд без утверждения запрещён", nil, domain.StageEpic, domain.StageRequirements, false},
		{"вперёд после утверждения разрешён", []domain.Stage{domain.StageEpic}, domain.StageEpic, domain.StageRequirements, true},
		{"Requirements→Architecture после утверждения", []domain.Stage{domain.StageRequirements}, domain.StageRequirements, domain.StageArchitecture, true},
		{"Implementation→Build после утверждения", []domain.Stage{domain.StageImplementation}, domain.StageImplementation, domain.StageBuild, true},
		{"пропуск этапа запрещён даже при утверждении", []domain.Stage{domain.StageEpic}, domain.StageEpic, domain.StageArchitecture, false},
		{"назад разрешён без утверждения", nil, domain.StageRequirements, domain.StageEpic, true},
		{"Build→Implementation назад разрешён", nil, domain.StageBuild, domain.StageImplementation, true},
		{"возврат через несколько этапов запрещён", nil, domain.StageBuild, domain.StageEpic, false},
		{"на тот же этап запрещён", []domain.Stage{domain.StageEpic}, domain.StageEpic, domain.StageEpic, false},
		{"после последнего этапа некуда", []domain.Stage{domain.StageBuild}, domain.StageBuild, domain.Stage("deploy"), false},
		{"неизвестный исходный этап", nil, domain.Stage("nope"), domain.StageEpic, false},
		{"неизвестный целевой этап", nil, domain.StageEpic, domain.Stage("nope"), false},
		{"пустые значения", nil, domain.Stage(""), domain.Stage(""), false},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m, _, _ := newMockedManager()
			for _, s := range tt.approved {
				// Этап не текущий (или без побочных эффектов): достаточно статуса.
				m.statuses[s] = domain.Approved
			}
			assert.Equal(t, tt.want, m.CanTransition(tt.from, tt.to))
		})
	}
}

// TestStageManager_Transition_ApproveCurrent — утверждение текущего этапа:
// артефакты утверждаются, делается коммит с путями файлов, этап продвигается.
func TestStageManager_Transition_ApproveCurrent(t *testing.T) {
	t.Parallel()
	m, store, g := newMockedManager()
	m.SetArtifactsDir("docs")

	store.On("ListByStage", domain.StageEpic).Return([]*domain.Artifact{
		testutil.NewArtifact(testutil.WithID("epic_001")),
		testutil.NewArtifact(testutil.WithID("epic_002")),
	}, nil).Once()
	store.On("UpdateStatus", "epic_001", domain.Approved).Return(nil).Once()
	store.On("UpdateStatus", "epic_002", domain.Approved).Return(nil).Once()
	g.On("Commit", "Approve epic", []string{"docs/epic_001.md", "docs/epic_002.md"}).Return(nil).Once()

	require.NoError(t, m.Transition(domain.StageEpic, domain.Approved))

	assert.Equal(t, domain.StageRequirements, m.GetCurrentStage())
	assert.Equal(t, domain.Approved, m.GetStageStatus(domain.StageEpic))
	store.AssertExpectations(t)
	g.AssertExpectations(t)
}

// TestStageManager_Transition_EmptyStage — у этапа нет артефактов: коммит
// всё равно создаётся (с пустым списком файлов), этап продвигается.
func TestStageManager_Transition_EmptyStage(t *testing.T) {
	t.Parallel()
	m, store, g := newMockedManager()
	store.On("ListByStage", domain.StageEpic).Return(nil, nil)
	g.On("Commit", "Approve epic", []string{}).Return(nil)

	require.NoError(t, m.Transition(domain.StageEpic, domain.Approved))
	assert.Equal(t, domain.StageRequirements, m.GetCurrentStage())
	store.AssertNotCalled(t, "UpdateStatus", mock.Anything, mock.Anything)
}

// TestStageManager_Transition_LastStageStays — утверждение последнего
// этапа не выводит текущий этап за пределы списка.
func TestStageManager_Transition_LastStageStays(t *testing.T) {
	t.Parallel()
	m, store, g := newMockedManager()
	m.current = domain.StageBuild
	store.On("ListByStage", domain.StageBuild).Return(nil, nil)
	g.On("Commit", "Approve build", mock.Anything).Return(nil)

	require.NoError(t, m.Transition(domain.StageBuild, domain.Approved))
	assert.Equal(t, domain.StageBuild, m.GetCurrentStage())
}

// TestStageManager_Transition_NoSideEffects — Review/Draft и утверждение
// не текущего этапа не обращаются ни к хранилищу, ни к git.
func TestStageManager_Transition_NoSideEffects(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		stage  domain.Stage
		status domain.Status
	}{
		{"Review текущего этапа", domain.StageEpic, domain.Review},
		{"Draft текущего этапа", domain.StageEpic, domain.Draft},
		{"Approved не текущего этапа", domain.StageArchitecture, domain.Approved},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m, store, g := newMockedManager()
			require.NoError(t, m.Transition(tt.stage, tt.status))
			assert.Equal(t, tt.status, m.GetStageStatus(tt.stage))
			assert.Equal(t, domain.StageEpic, m.GetCurrentStage())
			store.AssertNotCalled(t, "ListByStage", mock.Anything)
			g.AssertNotCalled(t, "Commit", mock.Anything, mock.Anything)
		})
	}
}

// TestStageManager_Transition_Errors — сбои хранилища и git: ошибка
// пробрасывается, статус этапа откатывается, текущий этап не меняется.
// При сбое после успешных UpdateStatus артефакты тоже откатываются
// (best-effort rollback — см. approveStage).
func TestStageManager_Transition_Errors(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	one := []*domain.Artifact{testutil.NewArtifact(testutil.WithID("epic_001"))}

	tests := []struct {
		name    string
		arrange func(*mocks.MockArtifactStore, *mocks.MockGitProvider)
		wantMsg string
	}{
		{"ошибка чтения артефактов", func(s *mocks.MockArtifactStore, g *mocks.MockGitProvider) {
			s.On("ListByStage", domain.StageEpic).Return(nil, boom)
		}, "чтение артефактов"},
		{"ошибка утверждения артефакта", func(s *mocks.MockArtifactStore, g *mocks.MockGitProvider) {
			s.On("ListByStage", domain.StageEpic).Return(one, nil)
			s.On("UpdateStatus", "epic_001", domain.Approved).Return(boom)
		}, "утверждение артефакта"},
		{"ошибка git-коммита", func(s *mocks.MockArtifactStore, g *mocks.MockGitProvider) {
			s.On("ListByStage", domain.StageEpic).Return(one, nil)
			s.On("UpdateStatus", "epic_001", domain.Approved).Return(nil)
			// Коммит не удался — этап не утверждён: артефакт откатывается
			// к прежнему статусу (Draft у фикстуры testutil.NewArtifact).
			s.On("UpdateStatus", "epic_001", domain.Draft).Return(nil)
			g.On("Commit", "Approve epic", mock.Anything).Return(boom)
		}, "git commit"},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m, store, g := newMockedManager()
			tt.arrange(store, g)

			err := m.Transition(domain.StageEpic, domain.Approved)

			require.Error(t, err)
			assert.ErrorIs(t, err, boom)
			assert.Contains(t, err.Error(), tt.wantMsg)
			assert.Equal(t, domain.Draft, m.GetStageStatus(domain.StageEpic), "статус должен откатиться")
			assert.Equal(t, domain.StageEpic, m.GetCurrentStage(), "этап не должен продвинуться")
			// AssertExpectations проверяет, что все зарегистрированные
			// ожидания (включая откат статуса артефакта) были вызваны.
			store.AssertExpectations(t)
			g.AssertExpectations(t)
		})
	}
}

// TestStageManager_Transition_RollbackKeepsPreviousStatus — откат
// возвращает именно прежний статус (Review), а не всегда Draft.
func TestStageManager_Transition_RollbackKeepsPreviousStatus(t *testing.T) {
	t.Parallel()
	m, store, _ := newMockedManager()
	require.NoError(t, m.Transition(domain.StageEpic, domain.Review))
	store.On("ListByStage", domain.StageEpic).Return(nil, errors.New("fail"))

	require.Error(t, m.Transition(domain.StageEpic, domain.Approved))
	assert.Equal(t, domain.Review, m.GetStageStatus(domain.StageEpic))
}

// TestStageManager_Transition_InvalidArgs — неизвестные этап и статус.
func TestStageManager_Transition_InvalidArgs(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		stage  domain.Stage
		status domain.Status
	}{
		{"неизвестный этап", domain.Stage("nope"), domain.Approved},
		{"пустой этап", domain.Stage(""), domain.Approved},
		{"неизвестный статус", domain.StageEpic, domain.Status("done")},
		{"пустой статус", domain.StageEpic, domain.Status("")},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m, store, g := newMockedManager()
			assert.Error(t, m.Transition(tt.stage, tt.status))
			assert.Equal(t, domain.StageEpic, m.GetCurrentStage())
			store.AssertNotCalled(t, "ListByStage", mock.Anything)
			g.AssertNotCalled(t, "Commit", mock.Anything, mock.Anything)
		})
	}
}

// TestStageManager_GetStageStatus_Unknown — для неизвестного этапа
// возвращается Draft по умолчанию.
func TestStageManager_GetStageStatus_Unknown(t *testing.T) {
	t.Parallel()
	m, _, _ := newMockedManager()
	assert.Equal(t, domain.Draft, m.GetStageStatus(domain.Stage("nope")))
	assert.Equal(t, domain.StageEpic, m.GetCurrentStage())
}

// TestStageManager_SetArtifactsDir — пустая папка игнорируется.
func TestStageManager_SetArtifactsDir(t *testing.T) {
	t.Parallel()
	m, _, _ := newMockedManager()
	m.SetArtifactsDir("")
	assert.Equal(t, DefaultArtifactsDir, m.artifactsDir)
	m.SetArtifactsDir("custom")
	assert.Equal(t, "custom", m.artifactsDir)
}

// TestStageManager_Concurrent — параллельные чтения и переходы не вызывают
// гонок (запускать с -race) и не портят состояние.
func TestStageManager_Concurrent(t *testing.T) {
	t.Parallel()
	m, store, g := newMockedManager()
	store.On("ListByStage", mock.Anything).Return(nil, nil).Maybe()
	g.On("Commit", mock.Anything, mock.Anything).Return(nil).Maybe()

	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(3)
		go func() {
			defer wg.Done()
			_ = m.Transition(domain.StageEpic, domain.Review)
		}()
		go func() {
			defer wg.Done()
			_ = m.CanTransition(domain.StageEpic, domain.StageRequirements)
			_ = m.Statuses()
		}()
		go func() {
			defer wg.Done()
			_ = m.GetCurrentStage()
			_ = m.GetStageStatus(domain.StageEpic)
		}()
	}
	wg.Wait()

	assert.Equal(t, domain.Review, m.GetStageStatus(domain.StageEpic))
}

// TestStageManager_ApproveEveryStage — полный проход всех этапов,
// сообщение коммита соответствует этапу.
func TestStageManager_ApproveEveryStage(t *testing.T) {
	t.Parallel()
	m, store, g := newMockedManager()
	store.On("ListByStage", mock.Anything).Return(nil, nil)
	for _, st := range domain.AllStages {
		g.On("Commit", fmt.Sprintf("Approve %s", st), mock.Anything).Return(nil).Once()
	}

	for _, st := range domain.AllStages {
		require.NoError(t, m.Transition(st, domain.Approved), st)
	}
	assert.Equal(t, domain.StageBuild, m.GetCurrentStage())
	g.AssertExpectations(t)
}
