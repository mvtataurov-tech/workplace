package ui

import (
	"context"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	workapp "github.com/mvtataurov-tech/workplace/internal/app"
	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// =====================================================================
// Мок ИИ-валидатора этапа.
// =====================================================================

// stubValidator — заглушка workapp.StageValidator: возвращает заданный вердикт.
type stubValidator struct {
	result *domain.StageValidationResult
	err    error
}

func (s stubValidator) ValidateStage(context.Context, domain.Stage, string, string) (*domain.StageValidationResult, error) {
	return s.result, s.err
}

// failedVerdict — вердикт ИИ: этап не пройден, оценка 42/100, две кнопки.
func failedVerdict() *domain.StageValidationResult {
	return &domain.StageValidationResult{
		StagePassed:     false,
		ValidationScore: 42,
		FeedbackForUser: "В схеме БД нет индекса users.email",
		SuggestedActions: []domain.SuggestedAction{
			{ActionID: "fix_db_schema", Label: "Исправить схему БД"},
			{ActionID: "add_indexes", Label: "Добавить индексы"},
		},
	}
}

// passedVerdict — вердикт ИИ: этап пройден, оценка 91/100.
func passedVerdict() *domain.StageValidationResult {
	return &domain.StageValidationResult{
		StagePassed:     true,
		ValidationScore: 91,
		FeedbackForUser: "Этап выполнен корректно, требования покрыты",
	}
}

// =====================================================================
// Рендер блока валидации.
// =====================================================================

// TestRenderValidationBlockFailed — проваленный вердикт рендерится блоком:
// заголовок с этапом, «не пройден», оценка, feedback и кнопки-действия.
func TestRenderValidationBlockFailed(t *testing.T) {
	v := ValidationMessage{Stage: "Architecture", Result: *failedVerdict()}

	out := RenderValidationBlock(v, 70)

	assert.Contains(t, out, "ИИ-Валидация — Architecture")
	assert.Contains(t, out, "не пройден")
	assert.Contains(t, out, "42/100")
	assert.Contains(t, out, "В схеме БД нет индекса users.email", "feedback крупным шрифтом")
	assert.Contains(t, out, "[1] Исправить схему БД")
	assert.Contains(t, out, "[2] Добавить индексы")
	assert.NotContains(t, out, "❯", "без выбора курсора нет")
}

// TestRenderValidationBlockPassed — пройденный вердикт: зелёный статус,
// оценка и отсутствие кнопок.
func TestRenderValidationBlockPassed(t *testing.T) {
	v := ValidationMessage{Stage: "Epic", Result: *passedVerdict()}

	out := RenderValidationBlock(v, 70)

	assert.Contains(t, out, "Этап пройден")
	assert.NotContains(t, out, "не пройден")
	assert.Contains(t, out, "91/100")
	assert.Contains(t, out, "требования покрыты")
}

// TestRenderValidationBlockSelectedAction — выбранная кнопка подсвечивается курсором.
func TestRenderValidationBlockSelectedAction(t *testing.T) {
	v := ValidationMessage{Stage: "Architecture", Result: *failedVerdict(), Selected: 1}

	out := RenderValidationBlock(v, 70)

	assert.Contains(t, out, "❯ [2] Добавить индексы")
	assert.NotContains(t, out, "❯ [1]")
}

// TestChatViewRendersValidationBlock — блок валидации рисуется внутри чат-панели,
// а не как обычное сообщение истории.
func TestChatViewRendersValidationBlock(t *testing.T) {
	chat := NewChatPanel(&mockLLMClient{})
	assert.Nil(t, chat.LatestValidation())

	chat.AddValidation(ValidationMessage{Stage: "Epic", Result: *failedVerdict()})
	require.NotNil(t, chat.LatestValidation())

	out := chat.View("Epic", 80, 24, true)
	assert.Contains(t, out, "ИИ-Валидация — Epic")
	assert.Contains(t, out, "fix"+"/fix N") // подсказка про кнопки

	// Очистка чата убирает и блок валидации.
	require.True(t, chat.Clear())
	assert.Nil(t, chat.LatestValidation())
}

// TestBuildFixPrompt — промпт для ИИ содержит подпись действия и фидбек.
func TestBuildFixPrompt(t *testing.T) {
	prompt := buildFixPrompt(
		domain.SuggestedAction{ActionID: "fix_db_schema", Label: "Исправить схему БД"},
		"Ошибка: нет индекса users.email",
	)

	assert.Contains(t, prompt, "Исправить схему БД")
	assert.Contains(t, prompt, "Сгенерируй исправленный код/конфиг")
	assert.Contains(t, prompt, "нет индекса users.email")
}

// =====================================================================
// Блокировка утверждения («ведение за руку»).
// =====================================================================

// TestApproveBlockedWhenCanApproveFalse — Ctrl+Enter игнорируется при
// can_approve == false: ни коммита, ни утверждения, только тост-уведомление.
func TestApproveBlockedWhenCanApproveFalse(t *testing.T) {
	app, _, git := newHotkeyApp(t, DefaultConfig())
	app.canApprove = false
	app.suggestedActions = failedVerdict().SuggestedActions

	press(app, "ctrl+j") // ctrl+enter в терминале приходит как ctrl+j

	assert.Empty(t, git.commits, "этап не утверждён")
	assert.Equal(t, approvalBlockedNotice, app.notice)

	// Команда /approve блокируется так же и сообщает об этом в чате.
	sendChat(t, app, "/approve")
	assert.Empty(t, git.commits)
	assert.Contains(t, lastSystemMessage(app), approvalBlockedNotice)
}

// TestApproveAllowedWhenCanApproveTrue — при can_approve == true утверждение проходит.
func TestApproveAllowedWhenCanApproveTrue(t *testing.T) {
	app, _, git := newHotkeyApp(t, DefaultConfig())
	require.True(t, app.canApprove, "по умолчанию утверждение разрешено")

	press(app, "ctrl+j")

	assert.Equal(t, []string{"Approve epic"}, git.commits)
}

// TestValidationFailureBlocksApprove — сквозной путь: Stage Manager с
// непрошедшим валидатором возвращает ValidationFailedError; TUI перехватывает
// его, показывает блок валидации и блокирует утверждение.
func TestValidationFailureBlocksApprove(t *testing.T) {
	app, _, git := newHotkeyApp(t, DefaultConfig())
	app.stageManager.SetStageValidator(stubValidator{result: failedVerdict()})

	press(app, "ctrl+j")

	assert.Empty(t, git.commits, "побочные эффекты утверждения не наступили")
	assert.False(t, app.canApprove)
	require.Len(t, app.suggestedActions, 2)
	assert.Equal(t, "fix_db_schema", app.suggestedActions[0].ActionID)

	v := app.chat.LatestValidation()
	require.NotNil(t, v)
	assert.Contains(t, v.Result.FeedbackForUser, "индекса users.email")
	assert.Contains(t, app.View(), "ИИ-Валидация — epic")
}

// TestFixThenValidateUnblocksApprove — полный цикл «ведения за руку»:
// провал → /fix генерирует исправление → /validate пропускает этап →
// утверждение снова доступно.
func TestFixThenValidateUnblocksApprove(t *testing.T) {
	app, _, git := newHotkeyApp(t, DefaultConfig())
	app.stageManager.SetStageValidator(stubValidator{result: failedVerdict()})

	press(app, "ctrl+j") // провал валидации — блокировка
	require.False(t, app.canApprove)

	// /fix 1 — ИИ генерирует исправление по первой кнопке.
	handled, cmd := app.runSlashCommand("/fix 1")
	require.True(t, handled)
	_ = cmd // команда стриминга; в тесте достаточно факта отправки промпта

	last := app.chat.messages[len(app.chat.messages)-1]
	assert.Equal(t, "user", last.Role)
	assert.Contains(t, last.Content, "Исправить схему БД")
	assert.Contains(t, last.Content, "индекса users.email")

	// /validate — повторная проверка уже с прошедшим валидатором.
	app.stageManager.SetStageValidator(stubValidator{result: passedVerdict()})
	handled, cmd = app.runSlashCommand("/validate")
	require.True(t, handled)
	require.NotNil(t, cmd)
	app.Update(cmd()) // доставляем validationMsg

	assert.True(t, app.canApprove)
	assert.Empty(t, app.suggestedActions)
	v := app.chat.LatestValidation()
	require.NotNil(t, v)
	assert.True(t, v.Result.StagePassed)

	// Теперь утверждение проходит.
	press(app, "ctrl+j")
	assert.Equal(t, []string{"Approve epic"}, git.commits)
}

// TestValidateWithoutValidator — /validate без валидатора сообщает об ошибке.
func TestValidateWithoutValidator(t *testing.T) {
	app, _, _ := newHotkeyApp(t, DefaultConfig()) // у менеджера нет валидатора

	handled, cmd := app.runSlashCommand("/validate")
	require.True(t, handled)
	require.NotNil(t, cmd)

	msg, ok := cmd().(validationMsg)
	require.True(t, ok)
	require.Error(t, msg.err)

	app.Update(msg)
	assert.Contains(t, lastSystemMessage(app), "валидатор")
}

// =====================================================================
// Команда /fix и выбор кнопок стрелками.
// =====================================================================

// TestSlashFixByNumberAndActionID — /fix принимает номер кнопки (1-based)
// и action_id.
func TestSlashFixByNumberAndActionID(t *testing.T) {
	app, _, _ := newHotkeyApp(t, DefaultConfig())
	app.chat.AddValidation(ValidationMessage{Stage: "Architecture", Result: *failedVerdict()})
	app.suggestedActions = failedVerdict().SuggestedActions

	sendChat(t, app, "/fix 2")
	last := app.chat.messages[len(app.chat.messages)-1]
	assert.Equal(t, "user", last.Role)
	assert.Contains(t, last.Content, "Добавить индексы")
	assert.Equal(t, 1, app.selectedAction)

	sendChat(t, app, "/fix fix_db_schema")
	last = app.chat.messages[len(app.chat.messages)-1]
	assert.Contains(t, last.Content, "Исправить схему БД")
	assert.Equal(t, 0, app.selectedAction)
}

// TestSlashFixUnknownTarget — неизвестный аргумент /fix подсказывает доступные действия.
func TestSlashFixUnknownTarget(t *testing.T) {
	app, _, _ := newHotkeyApp(t, DefaultConfig())
	app.chat.AddValidation(ValidationMessage{Stage: "Architecture", Result: *failedVerdict()})
	app.suggestedActions = failedVerdict().SuggestedActions

	sendChat(t, app, "/fix 99")

	assert.Contains(t, lastSystemMessage(app), "/fix")
	assert.Contains(t, lastSystemMessage(app), "fix_db_schema")
}

// TestActionSelectionWithArrows — ←/→ выбирают кнопку-действие по кругу,
// подсветка обновляется в блоке чата.
func TestActionSelectionWithArrows(t *testing.T) {
	app, _, _ := newHotkeyApp(t, DefaultConfig())
	app.chat.AddValidation(ValidationMessage{Stage: "Architecture", Result: *failedVerdict()})
	app.suggestedActions = failedVerdict().SuggestedActions

	press(app, "right")
	assert.Equal(t, 1, app.selectedAction)
	assert.Equal(t, 1, app.chat.LatestValidation().Selected)

	press(app, "right") // по кругу: 2 кнопки → снова первая
	assert.Equal(t, 0, app.selectedAction)

	press(app, "left")
	assert.Equal(t, 1, app.selectedAction)
}

// TestEnterActivatesSelectedAction — Enter с пустым вводом нажимает
// выбранную стрелками кнопку: ИИ получает промпт-исправление.
func TestEnterActivatesSelectedAction(t *testing.T) {
	app, _, _ := newHotkeyApp(t, DefaultConfig())
	app.focus = FocusChat
	app.chat.AddValidation(ValidationMessage{Stage: "Architecture", Result: *failedVerdict()})
	app.suggestedActions = failedVerdict().SuggestedActions

	press(app, "right") // выбираем вторую кнопку
	require.Equal(t, 1, app.selectedAction)

	sendChat(t, app, "") // Enter с пустым вводом

	last := app.chat.messages[len(app.chat.messages)-1]
	assert.Equal(t, "user", last.Role)
	assert.Contains(t, last.Content, "Добавить индексы")
}

// TestMoveActionSelectionNoActions — стрелки не падают без активных действий.
func TestMoveActionSelectionNoActions(t *testing.T) {
	app, _, _ := newHotkeyApp(t, DefaultConfig())

	press(app, "right")
	press(app, "left")

	assert.Equal(t, 0, app.selectedAction)
}

// Проверка, что stubValidator удовлетворяет интерфейсу прикладного слоя.
var _ workapp.StageValidator = stubValidator{}

// Заглушка компилятора для неиспользуемого импорта tea в файле с тестами,
// где клавиши отправляются через хелпер press/key.
var _ = tea.KeyMsg{}
