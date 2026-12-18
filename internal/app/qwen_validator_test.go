// Тесты QwenValidator: строгий JSON, фолбэк-парсинг markdown-обёртки и
// текста вокруг JSON, нормализация оценки, содержание промпта, интеграция
// с StageManager (блокировка перехода при StagePassed == false).
package app

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
	"github.com/mvtataurov-tech/workplace/internal/testutil"
)

// stubChat — мок chatCompleter: возвращает заготовленный ответ и запоминает
// последние messages/opts для проверки промпта.
type stubChat struct {
	response     string
	err          error
	lastMessages []llm.Message
	lastOpts     llm.ChatOptions
	calls        int
}

func (s *stubChat) Chat(_ context.Context, messages []llm.Message, opts llm.ChatOptions) (*llm.Response, error) {
	s.calls++
	s.lastMessages = messages
	s.lastOpts = opts
	if s.err != nil {
		return nil, s.err
	}
	return &llm.Response{Content: s.response}, nil
}

// passedJSON — валидный ответ «этап пройден».
const passedJSON = `{
  "stage_passed": true,
  "validation_score": 92,
  "feedback_for_user": "Требования полны и связны. Отличный этап!",
  "suggested_actions": [{"action_id": "approve", "label": "Утвердить этап"}],
  "next_stage_hint": "Перейдём к архитектуре системы."
}`

// --- Разбор ответа валидатора ------------------------------------------------------

func TestQwenValidatorValidJSON(t *testing.T) {
	stub := &stubChat{response: passedJSON}
	v := NewQwenValidator(stub)

	res, err := v.ValidateStage(context.Background(), domain.StageRequirements, `[{"id":"req_001"}]`, "Требования проекта")
	require.NoError(t, err)

	assert.True(t, res.StagePassed)
	assert.Equal(t, 92, res.ValidationScore)
	assert.Contains(t, res.FeedbackForUser, "связны")
	require.Len(t, res.SuggestedActions, 1)
	assert.Equal(t, "approve", res.SuggestedActions[0].ActionID)
	assert.Equal(t, "Утвердить этап", res.SuggestedActions[0].Label)
	assert.Contains(t, res.NextStageHint, "архитектуре")
}

func TestQwenValidatorMarkdownFallback(t *testing.T) {
	tests := []struct {
		name   string
		raw    string
		passed bool
		score  int
	}{
		{
			"markdown-блок с json",
			"Вот результат валидации:\n\n```json\n" + passedJSON + "\n```\n\nНадеюсь, помог!\n",
			true, 92,
		},
		{
			"markdown-блок без языка",
			fence3 + "\n" + passedJSON + "\n" + fence3,
			true, 92,
		},
		{
			"текст до и после JSON",
			`Анализирую этап... {"stage_passed": false, "validation_score": 40, "feedback_for_user": "Мало критериев.", "suggested_actions": [], "next_stage_hint": "Доработать требования."} Готово!`,
			false, 40,
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			v := NewQwenValidator(&stubChat{response: tt.raw})

			res, err := v.ValidateStage(context.Background(), domain.StageRequirements, "[]", "")
			require.NoError(t, err)
			assert.Equal(t, tt.passed, res.StagePassed)
			assert.Equal(t, tt.score, res.ValidationScore)
		})
	}
}

func TestQwenValidatorBrokenResponse(t *testing.T) {
	tests := []struct {
		name string
		raw  string
	}{
		{"совсем не JSON", "Этап выглядит хорошо, переходите дальше!"},
		{"обрезанный JSON", "```json\n{\"stage_passed\": true, \"validation_score\":"},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			v := NewQwenValidator(&stubChat{response: tt.raw})

			_, err := v.ValidateStage(context.Background(), domain.StageEpic, "[]", "")
			require.Error(t, err)
			assert.Contains(t, err.Error(), "разбор JSON-ответа валидатора")
			assert.Contains(t, err.Error(), `этапа "epic"`)
		})
	}
}

func TestQwenValidatorScoreClamped(t *testing.T) {
	v := NewQwenValidator(&stubChat{response: `{"stage_passed": true, "validation_score": 150}`})
	res, err := v.ValidateStage(context.Background(), domain.StageEpic, "[]", "")
	require.NoError(t, err)
	assert.Equal(t, 100, res.ValidationScore, "оценка сверху ограничивается 100")

	v = NewQwenValidator(&stubChat{response: `{"stage_passed": true, "validation_score": -7}`})
	res, err = v.ValidateStage(context.Background(), domain.StageEpic, "[]", "")
	require.NoError(t, err)
	assert.Equal(t, 0, res.ValidationScore, "оценка снизу ограничивается нулём")
}

// --- Промпт и запрос ------------------------------------------------------------------

func TestQwenValidatorPromptContent(t *testing.T) {
	stub := &stubChat{response: passedJSON}
	v := NewQwenValidator(stub, "qwen2.5-coder:32b")

	_, err := v.ValidateStage(context.Background(), domain.StageArchitecture,
		`[{"id":"arch_001","title":"Схема"}]`, "REQ-1: вход по паролю")
	require.NoError(t, err)
	require.Len(t, stub.lastMessages, 2)

	system := stub.lastMessages[0]
	assert.Equal(t, "system", system.Role)
	// Жёсткие правила строгого JSON присутствуют дословно.
	assert.Contains(t, system.Content, "ТЫ ОБЯЗАН ОТВЕЧАТЬ ТОЛЬКО ВАЛИДНЫМ JSON")
	assert.Contains(t, system.Content, "НЕ ИСПОЛЬЗУЙ MARKDOWN ("+fence3+"json)")
	assert.Contains(t, system.Content, "НЕ ДОБАВЛЯЙ ТЕКСТ ДО ИЛИ ПОСЛЕ JSON")
	// Схема ответа описана.
	assert.Contains(t, system.Content, `"stage_passed"`)
	assert.Contains(t, system.Content, `"suggested_actions"`)

	user := stub.lastMessages[1]
	assert.Equal(t, "user", user.Role)
	assert.Contains(t, user.Content, "Этап: architecture")
	assert.Contains(t, user.Content, "arch_001", "состояние этапа в запросе")
	assert.Contains(t, user.Content, "REQ-1: вход по паролю", "требования в запросе")

	// Модель и низкая температура.
	assert.Equal(t, "qwen2.5-coder:32b", stub.lastOpts.Model)
	require.NotNil(t, stub.lastOpts.Temperature)
	assert.InEpsilon(t, 0.1, float64(*stub.lastOpts.Temperature), 1e-6)
}

func TestQwenValidatorEmptyRequirementsAndErrors(t *testing.T) {
	// Пустые требования — прочерк в промпте.
	stub := &stubChat{response: passedJSON}
	v := NewQwenValidator(stub)
	_, err := v.ValidateStage(context.Background(), domain.StageEpic, "[]", "  ")
	require.NoError(t, err)
	assert.Contains(t, stub.lastMessages[1].Content, "(не заданы)")

	// Сбой LLM — ошибка оборачивается.
	v = NewQwenValidator(&stubChat{err: assert.AnError})
	_, err = v.ValidateStage(context.Background(), domain.StageEpic, "[]", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "запрос валидатора этапа")

	// Пустой провайдер.
	_, err = NewQwenValidator(nil).ValidateStage(context.Background(), domain.StageEpic, "[]", "")
	require.Error(t, err)
}

// --- Интеграция со StageManager ---------------------------------------------------------

func TestStageManager_ValidationBlocksTransition(t *testing.T) {
	m, store, g := newMockedManager()

	one := []*domain.Artifact{testutil.NewArtifact(testutil.WithID("epic_001"))}
	store.On("ListByStage", domain.StageEpic).Return(one, nil)
	store.On("ListByStage", domain.StageRequirements).Return(nil, nil)

	stub := &stubChat{response: "```json\n" + `{"stage_passed": false, "validation_score": 40,` +
		` "feedback_for_user": "Добавьте критерии приёмки к каждому требованию.",` +
		` "suggested_actions": [], "next_stage_hint": "Уточнить требования."}` + "\n```"}
	m.SetStageValidator(NewQwenValidator(stub))

	err := m.Transition(domain.StageEpic, domain.Approved)

	// Ошибка специального типа: TUI перехватывает через errors.Is и ErrorAs.
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrValidationFailed)
	var vfe *ValidationFailedError
	require.ErrorAs(t, err, &vfe)
	assert.Equal(t, domain.StageEpic, vfe.Stage)
	require.NotNil(t, vfe.Result)
	assert.Equal(t, 40, vfe.Result.ValidationScore)
	assert.Contains(t, vfe.Result.FeedbackForUser, "критерии приёмки")
	assert.Contains(t, err.Error(), "40/100")

	// Состояние этапа передано в промпт валидатора.
	require.Len(t, stub.lastMessages, 2)
	assert.Contains(t, stub.lastMessages[1].Content, "epic_001")

	// Побочных эффектов нет: ни утверждения артефактов, ни коммита;
	// статус и текущий этап не изменились.
	store.AssertNotCalled(t, "UpdateStatus", mock.Anything, mock.Anything)
	g.AssertNotCalled(t, "Commit", mock.Anything, mock.Anything)
	assert.Equal(t, domain.Draft, m.GetStageStatus(domain.StageEpic))
	assert.Equal(t, domain.StageEpic, m.GetCurrentStage())
}

func TestStageManager_ValidationPassesAndApproves(t *testing.T) {
	m, store, g := newMockedManager()

	one := []*domain.Artifact{testutil.NewArtifact(testutil.WithID("epic_001"))}
	// ListByStage вызывается дважды: валидация + утверждение артефактов.
	store.On("ListByStage", domain.StageEpic).Return(one, nil)
	store.On("ListByStage", domain.StageRequirements).Return(nil, nil)
	store.On("UpdateStatus", "epic_001", domain.Approved).Return(nil)
	g.On("Commit", "Approve epic", []string{DefaultArtifactsDir + "/epic_001.md"}).Return(nil)

	m.SetStageValidator(NewQwenValidator(&stubChat{response: passedJSON}))

	require.NoError(t, m.Transition(domain.StageEpic, domain.Approved))

	assert.Equal(t, domain.StageRequirements, m.GetCurrentStage())
	assert.Equal(t, domain.Approved, m.GetStageStatus(domain.StageEpic))

	// Последний успешный вердикт доступен для UI.
	lv := m.LastValidation()
	require.NotNil(t, lv)
	assert.True(t, lv.StagePassed)
	assert.Equal(t, 92, lv.ValidationScore)
}

func TestStageManager_ValidationFailsClosedOnLLMError(t *testing.T) {
	// Сбой LLM/парсинга блокирует утверждение (fail-closed): этап не
	// остаётся «утверждённым» без подтверждения валидатора.
	m, store, g := newMockedManager()
	store.On("ListByStage", mock.Anything).Return(nil, nil)
	g.On("Commit", mock.Anything, mock.Anything).Return(nil)

	m.SetStageValidator(NewQwenValidator(&stubChat{err: assert.AnError}))

	err := m.Transition(domain.StageEpic, domain.Approved)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "валидация этапа")
	assert.NotErrorIs(t, err, ErrValidationFailed, "сбой валидатора — не вердикт \"не пройдено\"")

	g.AssertNotCalled(t, "Commit", mock.Anything, mock.Anything)
	assert.Equal(t, domain.StageEpic, m.GetCurrentStage())
}

func TestStageManager_ValidationSkippedWithoutValidator(t *testing.T) {
	// Обратная совместимость: без валидатора Transition работает как раньше.
	m, store, g := newMockedManager()
	store.On("ListByStage", mock.Anything).Return(nil, nil)
	g.On("Commit", "Approve epic", mock.Anything).Return(nil)

	require.NoError(t, m.Transition(domain.StageEpic, domain.Approved))
	assert.Nil(t, m.LastValidation())
}
