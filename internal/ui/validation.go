package ui

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// approvalBlockedNotice — тост-уведомление, когда утверждение этапа заблокировано:
// ИИ-валидация не пройдена и пользователь ещё не выполнил рекомендации.
const approvalBlockedNotice = "Этап не пройден. Сначала выполните рекомендации ИИ"

// validationWarnScore — нижняя граница оценки для жёлтого бордера блока
// валидации: ниже (и без stage_passed) блок красный, выше — жёлтый.
const validationWarnScore = 60

// ValidationMessage — вердикт ИИ-Архитектора и Валидатора для этапа.
// Отображается в чате не как обычное сообщение, а как выделенный блок
// с рамкой (см. RenderValidationBlock): цвет рамки зависит от результата,
// feedback_for_user — крупным жирным шрифтом, suggested_actions —
// интерактивными кнопками.
type ValidationMessage struct {
	Stage    string                       // название этапа («Architecture»)
	Result   domain.StageValidationResult // вердикт валидатора
	Selected int                          // индекс выбранной кнопки-действия (←/→)
}

// validationMsg — асинхронный результат команды /validate: LLM-вызов
// валидатора выполняется в горутине bubbletea, чтобы не блокировать Update.
type validationMsg struct {
	stage  domain.Stage
	result *domain.StageValidationResult
	err    error
}

// validationBorderColor подбирает цвет рамки блока валидации:
// зелёный — этап пройден; красный — провален и оценка низкая;
// жёлтый — провален, но оценка близка к порогу (косметические замечания).
func validationBorderColor(r domain.StageValidationResult) lipgloss.Color {
	switch {
	case r.StagePassed:
		return successColor
	case r.ValidationScore < validationWarnScore:
		return errorColor
	default:
		return warningColor
	}
}

// RenderValidationBlock отрисовывает вердикт ИИ-валидатора выделенным
// блоком: заголовок с этапом, вердикт с оценкой, feedback крупным шрифтом,
// подсказка следующего этапа и кнопки suggested_actions (выбранная —
// курсором ❯). Рамка: зелёная при успехе, жёлтая/красная по оценке.
func RenderValidationBlock(v ValidationMessage, width int) string {
	if width < 24 {
		width = 24
	}
	r := v.Result
	borderColor := validationBorderColor(r)

	headerStyle := lipgloss.NewStyle().Bold(true).Foreground(borderColor)
	feedbackStyle := lipgloss.NewStyle().Bold(true).Foreground(fgColor).Width(width - 8)

	var b strings.Builder

	b.WriteString(headerStyle.Render("ИИ-Валидация — " + v.Stage))
	b.WriteString("\n")

	verdict := fmt.Sprintf("✗ Этап не пройден · оценка %d/100", r.ValidationScore)
	verdictStyle := failLineStyle
	if r.StagePassed {
		verdict = fmt.Sprintf("✓ Этап пройден · оценка %d/100", r.ValidationScore)
		verdictStyle = okLineStyle
	}
	b.WriteString(verdictStyle.Render(verdict))

	// Feedback для пользователя — крупный (жирный) читаемый текст.
	if fb := strings.TrimSpace(r.FeedbackForUser); fb != "" {
		b.WriteString("\n\n")
		b.WriteString(feedbackStyle.Render(fb))
	}

	if hint := strings.TrimSpace(r.NextStageHint); hint != "" {
		b.WriteString("\n")
		b.WriteString(hintStyle.Render("Дальше: " + hint))
	}

	// Кнопки-подсказки ИИ: выбранная подсвечивается акцентом с курсором.
	if len(r.SuggestedActions) > 0 {
		b.WriteString("\n\n")
		for i, act := range r.SuggestedActions {
			marker, style := "  ", lipgloss.NewStyle()
			if i == v.Selected {
				marker = "❯ "
				style = lipgloss.NewStyle().Bold(true).Foreground(accentColor)
			}
			b.WriteString(style.Render(marker + fmt.Sprintf("[%d] %s", i+1, act.Label)))
			b.WriteString("\n")
		}
		b.WriteString(hintStyle.Render("←/→ — выбор · Enter или /fix N — выполнить"))
	}

	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(borderColor).
		Padding(0, 1).
		Width(width).
		Render(b.String())
}

// buildFixPrompt формирует промпт для LLM при активации действия ИИ:
// модель должна сгенерировать исправление, устраняющее ошибку из фидбека.
func buildFixPrompt(action domain.SuggestedAction, feedback string) string {
	feedback = strings.TrimSpace(feedback)
	if feedback == "" {
		feedback = "(см. фидбек валидации выше)"
	}
	return fmt.Sprintf(
		"Пользователь выбрал действие «%s». Сгенерируй исправленный код/конфиг "+
			"для текущего состояния, чтобы устранить следующую ошибку: %s",
		action.Label, feedback,
	)
}

// applyValidationResult применяет вердикт ИИ-валидатора к состоянию
// приложения: сохраняет блок валидации в чат и переключает флаг canApprove.
// Провал — утверждение этапа блокируется (кроме /fix-кнопок), успех —
// снимается блокировка и кнопки прошлого вердикта очищаются.
func (a *App) applyValidationResult(stage domain.Stage, result *domain.StageValidationResult) {
	if result == nil {
		return
	}
	a.chat.AddValidation(ValidationMessage{Stage: string(stage), Result: *result})

	if result.StagePassed {
		a.canApprove = true
		a.suggestedActions = nil
		a.selectedAction = 0
		return
	}

	a.canApprove = false
	a.suggestedActions = result.SuggestedActions
	a.selectedAction = 0
	a.notice = "этап не пройден — следуйте рекомендациям ИИ"
}

// moveActionSelection перемещает выбор кнопки-действия из вердикта ИИ
// (клавиши ←/→, по кругу). Подсветка обновляется и в блоке чата.
func (a *App) moveActionSelection(delta int) {
	n := len(a.suggestedActions)
	if n == 0 {
		return
	}
	a.selectedAction = (a.selectedAction + delta + n) % n
	if v := a.chat.LatestValidation(); v != nil {
		v.Selected = a.selectedAction
	}
}

// resolveFixTarget определяет, какое из предложенных действий выполнить:
// пустой аргумент — выбранное стрелками; число — номер кнопки (1-based);
// иначе — поиск по action_id или подстроке label.
func (a *App) resolveFixTarget(args string) (int, bool) {
	args = strings.TrimSpace(args)
	if args == "" {
		return a.selectedAction, len(a.suggestedActions) > 0
	}
	if n, err := strconv.Atoi(args); err == nil && n >= 1 && n <= len(a.suggestedActions) {
		return n - 1, true
	}
	lower := strings.ToLower(args)
	for i, act := range a.suggestedActions {
		if strings.EqualFold(act.ActionID, args) || strings.Contains(strings.ToLower(act.Label), lower) {
			return i, true
		}
	}
	return 0, false
}

// runSuggestedAction активирует действие из вердикта ИИ: формирует промпт
// «Пользователь выбрал действие …» с фидбеком валидации и отправляет его LLM,
// чтобы тот сгенерировал исправление. Возвращает команду стриминга ответа.
func (a *App) runSuggestedAction(i int) tea.Cmd {
	if i < 0 || i >= len(a.suggestedActions) {
		a.chat.AddSystemMessage("⚠ Нет предложенных действий ИИ: пройдите валидацию " +
			"(/validate) или утвердите этап")
		return nil
	}

	action := a.suggestedActions[i]
	feedback := ""
	if v := a.chat.LatestValidation(); v != nil {
		v.Selected = i
		feedback = v.Result.FeedbackForUser
	}
	a.selectedAction = i

	prompt := buildFixPrompt(action, feedback)
	a.chat.AddSystemMessage(fmt.Sprintf("→ Действие «%s»: ИИ генерирует исправление…", action.Label))
	return a.withStreamTick(a.chat.SendMessage(prompt))
}

// validateCurrentStage запускает асинхронную ИИ-валидацию ТЕКУЩЕГО этапа
// (команда /validate): те же входные данные и валидатор, что и при утверждении,
// но без побочных эффектов. Результат приходит сообщением validationMsg.
func (a *App) validateCurrentStage() tea.Cmd {
	sm := a.stageManager
	if sm == nil {
		a.chat.AddSystemMessage("⚠ Stage Manager недоступен")
		return nil
	}
	stage := sm.GetCurrentStage()
	return func() tea.Msg {
		result, err := sm.ValidateCurrent(context.Background())
		return validationMsg{stage: stage, result: result, err: err}
	}
}

// suggestedActionsHint — список активных действий для подсказки /fix.
func suggestedActionsHint(actions []domain.SuggestedAction) string {
	if len(actions) == 0 {
		return "(нет активных действий)"
	}
	parts := make([]string, 0, len(actions))
	for i, act := range actions {
		parts = append(parts, fmt.Sprintf("%d) %s [%s]", i+1, act.Label, act.ActionID))
	}
	return strings.Join(parts, "; ")
}
