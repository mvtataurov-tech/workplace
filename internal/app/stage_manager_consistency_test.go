// Тесты консистентности состояния при утверждении этапа (StageManager):
//
//   - rollback: ArtifactStore не поддерживает транзакции, поэтому при сбое
//     UpdateStatus на середине списка или при сбое git-коммита артефакты,
//     уже переведённые в Approved, возвращаются к прежнему статусу;
//   - TOCTOU: ИИ-валидация проходит до захвата m.mu.Lock(); состояние
//     артефактов перечитывается под блокировкой и сверяется по fingerprint —
//     изменилось с момента валидации, утверждение блокируется.
package app

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/testutil"
)

// =====================================================================
// Rollback статусов артефактов (approveStage).
// =====================================================================

// TestStageManager_Transition_RollbackOnUpdateStatusFailure — UpdateStatus
// падает на 3-м артефакте из 5: первые два, уже записанные как Approved в
// хранилище, откатываются через UpdateStatus к своим прежним статусам;
// коммита нет, этап и текущий шаг не продвинулись.
func TestStageManager_Transition_RollbackOnUpdateStatusFailure(t *testing.T) {
	t.Parallel()
	m, store, g := newMockedManager()

	five := []*domain.Artifact{
		testutil.NewArtifact(testutil.WithID("a_001"), testutil.WithStatus(domain.Review)),
		testutil.NewArtifact(testutil.WithID("a_002"), testutil.WithStatus(domain.Draft)),
		testutil.NewArtifact(testutil.WithID("a_003"), testutil.WithStatus(domain.Review)),
		testutil.NewArtifact(testutil.WithID("a_004"), testutil.WithStatus(domain.Draft)),
		testutil.NewArtifact(testutil.WithID("a_005"), testutil.WithStatus(domain.Review)),
	}
	boom := errors.New("boom")

	store.On("ListByStage", domain.StageEpic).Return(five, nil)
	store.On("UpdateStatus", "a_001", domain.Approved).Return(nil)
	store.On("UpdateStatus", "a_002", domain.Approved).Return(nil)
	store.On("UpdateStatus", "a_003", domain.Approved).Return(boom) // сбой на 3-м из 5
	// Ожидаемый откат: a_001 и a_002 возвращаются к прежним статусам.
	store.On("UpdateStatus", "a_001", domain.Review).Return(nil)
	store.On("UpdateStatus", "a_002", domain.Draft).Return(nil)

	err := m.Transition(domain.StageEpic, domain.Approved)

	require.Error(t, err)
	assert.ErrorIs(t, err, boom)
	assert.Contains(t, err.Error(), "утверждение артефакта")

	// Откат первых двух артефактов выполнен.
	store.AssertCalled(t, "UpdateStatus", "a_001", domain.Review)
	store.AssertCalled(t, "UpdateStatus", "a_002", domain.Draft)
	// a_003/a_004/a_005 не тронуты — откатывать их нечего.
	store.AssertNotCalled(t, "UpdateStatus", "a_004", mock.Anything)
	store.AssertNotCalled(t, "UpdateStatus", "a_005", mock.Anything)

	// До git-коммита дело не дошло; этап не утверждён и не продвинулся.
	g.AssertNotCalled(t, "Commit", mock.Anything, mock.Anything)
	assert.Equal(t, domain.Draft, m.GetStageStatus(domain.StageEpic))
	assert.Equal(t, domain.StageEpic, m.GetCurrentStage())
}

// TestStageManager_Transition_RollbackOnGitFailure — все артефакты
// утверждены в хранилище, но git-коммит упал: статусы всех артефактов
// откатываются к прежним (иначе в хранилище остались бы Approved без коммита).
func TestStageManager_Transition_RollbackOnGitFailure(t *testing.T) {
	t.Parallel()
	m, store, g := newMockedManager()

	two := []*domain.Artifact{
		testutil.NewArtifact(testutil.WithID("epic_001"), testutil.WithStatus(domain.Review)),
		testutil.NewArtifact(testutil.WithID("epic_002"), testutil.WithStatus(domain.Draft)),
	}
	boom := errors.New("commit failed")

	store.On("ListByStage", domain.StageEpic).Return(two, nil)
	store.On("UpdateStatus", "epic_001", domain.Approved).Return(nil)
	store.On("UpdateStatus", "epic_002", domain.Approved).Return(nil)
	// Откат обоих артефактов к прежним статусам.
	store.On("UpdateStatus", "epic_001", domain.Review).Return(nil)
	store.On("UpdateStatus", "epic_002", domain.Draft).Return(nil)
	g.On("Commit", "Approve epic", mock.Anything).Return(boom)

	err := m.Transition(domain.StageEpic, domain.Approved)

	require.Error(t, err)
	assert.ErrorIs(t, err, boom)
	assert.Contains(t, err.Error(), "git commit")

	store.AssertCalled(t, "UpdateStatus", "epic_001", domain.Review)
	store.AssertCalled(t, "UpdateStatus", "epic_002", domain.Draft)
	assert.Equal(t, domain.Draft, m.GetStageStatus(domain.StageEpic))
	assert.Equal(t, domain.StageEpic, m.GetCurrentStage())
}

// TestStageManager_Transition_RollbackFailureReported — сбой и на утверждении,
// и на самом откате: обе ошибки попадают в результат (errors.Join), чтобы
// несогласованность состояния была видна вызывающей стороне.
func TestStageManager_Transition_RollbackFailureReported(t *testing.T) {
	t.Parallel()
	m, store, g := newMockedManager()

	two := []*domain.Artifact{
		testutil.NewArtifact(testutil.WithID("epic_001"), testutil.WithStatus(domain.Review)),
		testutil.NewArtifact(testutil.WithID("epic_002"), testutil.WithStatus(domain.Draft)),
	}
	approveBoom := errors.New("update boom")
	rollbackBoom := errors.New("rollback boom")

	store.On("ListByStage", domain.StageEpic).Return(two, nil)
	store.On("UpdateStatus", "epic_001", domain.Approved).Return(nil)
	store.On("UpdateStatus", "epic_002", domain.Approved).Return(approveBoom)
	store.On("UpdateStatus", "epic_001", domain.Review).Return(rollbackBoom) // откат тоже упал

	err := m.Transition(domain.StageEpic, domain.Approved)

	require.Error(t, err)
	assert.ErrorIs(t, err, approveBoom, "основная ошибка сохранена")
	assert.ErrorIs(t, err, rollbackBoom, "ошибка отката добавлена через errors.Join")
	assert.Contains(t, err.Error(), "утверждение артефакта")
	assert.Contains(t, err.Error(), "откат артефакта")

	g.AssertNotCalled(t, "Commit", mock.Anything, mock.Anything)
	assert.Equal(t, domain.Draft, m.GetStageStatus(domain.StageEpic))
}

// TestStageManager_Transition_NoRollbackOnSuccess — успешное утверждение:
// откат не вызывается (лишних UpdateStatus к прежнему статусу нет).
func TestStageManager_Transition_NoRollbackOnSuccess(t *testing.T) {
	t.Parallel()
	m, store, g := newMockedManager()

	one := []*domain.Artifact{testutil.NewArtifact(testutil.WithID("epic_001"), testutil.WithStatus(domain.Review))}
	store.On("ListByStage", domain.StageEpic).Return(one, nil)
	store.On("UpdateStatus", "epic_001", domain.Approved).Return(nil)
	g.On("Commit", "Approve epic", mock.Anything).Return(nil)

	require.NoError(t, m.Transition(domain.StageEpic, domain.Approved))

	// Ровно один UpdateStatus — на утверждение; отката к Review нет.
	store.AssertCalled(t, "UpdateStatus", "epic_001", domain.Approved)
	store.AssertNotCalled(t, "UpdateStatus", "epic_001", domain.Review)
	assert.Equal(t, domain.StageRequirements, m.GetCurrentStage())
}

// =====================================================================
// TOCTOU-проверка между валидацией и утверждением.
// =====================================================================

// TestStageManager_Transition_TOCTUBlocksApproval — артефакты изменились
// между ИИ-валидацией (до захвата мьютекса) и коммитом: перечитывание под
// блокировкой даёт другой fingerprint, утверждение блокируется до повторной
// валидации. Побочных эффектов нет.
func TestStageManager_Transition_TOCTUBlocksApproval(t *testing.T) {
	t.Parallel()
	m, store, g := newMockedManager()

	validated := []*domain.Artifact{testutil.NewArtifact(testutil.WithID("epic_001"))}
	changed := []*domain.Artifact{
		testutil.NewArtifact(testutil.WithID("epic_001"), testutil.WithContent("# Изменено после валидации")),
	}

	// Первый вызов — состояние на момент валидации; второй (под m.mu.Lock(),
	// непосредственно перед approveStage) — артефакты уже изменены.
	store.On("ListByStage", domain.StageEpic).Return(validated, nil).Once()
	store.On("ListByStage", domain.StageEpic).Return(changed, nil)
	store.On("ListByStage", domain.StageRequirements).Return(nil, nil)

	m.SetStageValidator(NewQwenValidator(&stubChat{response: passedJSON}))

	err := m.Transition(domain.StageEpic, domain.Approved)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "изменилось с момента валидации")
	assert.NotErrorIs(t, err, ErrValidationFailed, "устаревшее состояние — не вердикт валидатора")

	// Побочных эффектов нет: ни утверждения артефактов, ни коммита.
	store.AssertNotCalled(t, "UpdateStatus", mock.Anything, mock.Anything)
	g.AssertNotCalled(t, "Commit", mock.Anything, mock.Anything)
	assert.Equal(t, domain.Draft, m.GetStageStatus(domain.StageEpic))
	assert.Equal(t, domain.StageEpic, m.GetCurrentStage())
}

// TestStageManager_Transition_TOCTUAddedArtifactBlocksApproval — между
// валидацией и коммитом появился новый артефакт этапа: fingerprint не
// совпал, утверждение блокируется.
func TestStageManager_Transition_TOCTUAddedArtifactBlocksApproval(t *testing.T) {
	t.Parallel()
	m, store, g := newMockedManager()

	validated := []*domain.Artifact{testutil.NewArtifact(testutil.WithID("epic_001"))}
	withExtra := append(append([]*domain.Artifact{}, validated...),
		testutil.NewArtifact(testutil.WithID("epic_002")))

	store.On("ListByStage", domain.StageEpic).Return(validated, nil).Once()
	store.On("ListByStage", domain.StageEpic).Return(withExtra, nil)
	store.On("ListByStage", domain.StageRequirements).Return(nil, nil)

	m.SetStageValidator(NewQwenValidator(&stubChat{response: passedJSON}))

	err := m.Transition(domain.StageEpic, domain.Approved)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "изменилось с момента валидации")
	g.AssertNotCalled(t, "Commit", mock.Anything, mock.Anything)
}

// TestStageManager_Transition_TOCTUSameStateApproves — состояние артефактов
// не изменилось: TOCTOU-проверка проходит и утверждение выполняется.
func TestStageManager_Transition_TOCTUSameStateApproves(t *testing.T) {
	t.Parallel()
	m, store, g := newMockedManager()

	same := []*domain.Artifact{testutil.NewArtifact(testutil.WithID("epic_001"))}
	store.On("ListByStage", domain.StageEpic).Return(same, nil) // валидация + перечитывание + утверждение
	store.On("ListByStage", domain.StageRequirements).Return(nil, nil)
	store.On("UpdateStatus", "epic_001", domain.Approved).Return(nil)
	g.On("Commit", "Approve epic", mock.Anything).Return(nil)

	m.SetStageValidator(NewQwenValidator(&stubChat{response: passedJSON}))

	require.NoError(t, m.Transition(domain.StageEpic, domain.Approved))
	assert.Equal(t, domain.StageRequirements, m.GetCurrentStage())
	assert.NotNil(t, m.LastValidation())
}

// TestStageManager_Transition_TOCTUCheckSkippedWithoutValidator — без
// валидатора fingerprint не вычисляется и перечитывание под блокировкой
// не выполняется: ListByStage вызывается ровно один раз (в approveStage).
func TestStageManager_Transition_TOCTUCheckSkippedWithoutValidator(t *testing.T) {
	t.Parallel()
	m, store, g := newMockedManager()

	calls := 0
	store.On("ListByStage", domain.StageEpic).Run(func(mock.Arguments) {
		calls++
	}).Return([]*domain.Artifact{testutil.NewArtifact(testutil.WithID("epic_001"))}, nil)
	store.On("UpdateStatus", "epic_001", domain.Approved).Return(nil)
	g.On("Commit", "Approve epic", mock.Anything).Return(nil)

	require.NoError(t, m.Transition(domain.StageEpic, domain.Approved))
	assert.Equal(t, 1, calls, "без валидатора состояние артефактов читается только в approveStage")
}

// TestArtifactsFingerprint — детерминированность, независимость от порядка,
// чувствительность к изменению содержимого/статуса и стабильность для
// пустого списка.
func TestArtifactsFingerprint(t *testing.T) {
	t.Parallel()

	a := testutil.NewArtifact(testutil.WithID("a_001"), testutil.WithStatus(domain.Review))
	b := testutil.NewArtifact(testutil.WithID("b_002"))

	// Детерминирован и не зависит от порядка артефактов.
	assert.Equal(t, artifactsFingerprint([]*domain.Artifact{a, b}),
		artifactsFingerprint([]*domain.Artifact{b, a}))

	// Чувствителен к изменению содержимого.
	aChanged := testutil.NewArtifact(testutil.WithID("a_001"), testutil.WithStatus(domain.Review),
		testutil.WithContent("# Другое тело"))
	assert.NotEqual(t, artifactsFingerprint([]*domain.Artifact{a, b}),
		artifactsFingerprint([]*domain.Artifact{aChanged, b}))

	// Чувствителен к изменению статуса.
	aStatus := testutil.NewArtifact(testutil.WithID("a_001"), testutil.WithStatus(domain.Draft))
	assert.NotEqual(t, artifactsFingerprint([]*domain.Artifact{a, b}),
		artifactsFingerprint([]*domain.Artifact{aStatus, b}))

	// Пустой список — стабильный хэш (не путать с «валидация не выполнялась»).
	assert.Equal(t, artifactsFingerprint(nil), artifactsFingerprint([]*domain.Artifact{}))
	assert.NotEmpty(t, artifactsFingerprint(nil))
}
