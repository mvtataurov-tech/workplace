// AGENT-UI-02: AgentPanel — панель AI-агента в TUI.
//
// Отображает текущий шаг, вызовы инструментов и результаты с цветовой
// разметкой (мысли — серые, вызовы — синие, результаты — белые, ошибки —
// красные, подтверждения — жёлтые), индикатор прогресса «Итерация 5/20 ·
// Токены: 12345/100000» и модальное окно подтверждения рискованных
// операций (AGENT-UI-01). Обновляется в реальном времени через tea.Msg,
// которые доставляет pump-канал раннера (паттерн BuildModel).
package ui

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/mvtataurov-tech/workplace/internal/app/agent"
)

// maxAgentLines — максимум строк вывода панели (старые отсекаются).
const maxAgentLines = 500

// --- Сообщения bubbletea ----------------------------------------------------

// agentThoughtMsg — мысль агента (текстовая часть ответа модели).
type agentThoughtMsg struct {
	iteration int
	text      string
}

// agentToolCallMsg — вызов инструмента агентом.
type agentToolCallMsg struct {
	iteration int
	name      string
	args      string // JSON аргументов с маскировкой секретов
	risk      string // safe|moderate|high|critical
}

// agentToolResultMsg — результат выполнения инструмента.
type agentToolResultMsg struct {
	iteration  int
	name       string
	output     string
	isError    bool
	durationMS int64
}

// agentApprovalMsg — агент запросил подтверждение операции (AGENT-UI-01):
// панель открывает модальное окно, App обрабатывает клавиши и вызывает
// AgentRun.Respond.
type agentApprovalMsg struct {
	req agent.ApprovalRequest
}

// agentProgressMsg — обновлённые счётчики прогресса.
type agentProgressMsg struct {
	iteration     int
	tokensUsed    int
	maxTokens     int
	maxIterations int
}

// agentDoneMsg — агент завершился: результат и ошибка (nil при успехе;
// нулевое значение — запасной вариант при закрытии насоса).
type agentDoneMsg struct {
	result *agent.AgentResult
	err    error
}

// --- Панель -----------------------------------------------------------------

// Вид строки вывода панели (цветовая разметка AGENT-UI-02).
const (
	lineThought  = iota // мысль агента — серая
	lineToolCall         // вызов инструмента — синий
	lineResult           // результат — белый
	lineError            // ошибка — красная
	lineApproval         // подтверждение — жёлтый
	lineSystem           // служебная строка — приглушённая
)

type agentLine struct {
	kind int
	text string
}

// AgentPanel — состояние и отрисовка панели агента.
type AgentPanel struct {
	task          string
	lines         []agentLine
	running       bool
	iteration     int
	maxIterations int
	tokensUsed    int
	maxTokens     int
	currentTool   string
	approval      *agent.ApprovalRequest // непусто, пока открыта модалка
	lastErr       error
	finishedAt    time.Time
	durationMS    int64
	showThoughts  bool
	showToolCalls bool
	pump          <-chan tea.Msg // насос сообщений раннера (SetPump)
}

// NewAgentPanel создаёт панель агента (мысли и вызовы инструментов видны).
func NewAgentPanel() AgentPanel {
	return AgentPanel{
		showThoughts:  true,
		showToolCalls: true,
		maxIterations: agent.DefaultMaxIterations,
	}
}

// SetShowThoughts включает/выключает стриминг мыслей агента.
func (p *AgentPanel) SetShowThoughts(on bool) { p.showThoughts = on }

// SetShowToolCalls включает/выключает отображение вызовов инструментов.
func (p *AgentPanel) SetShowToolCalls(on bool) { p.showToolCalls = on }

// SetPump подключает канал сообщений раннера: после каждого сообщения Update
// запрашивает следующее командой nextMsgCmd (паттерн BuildModel).
func (p *AgentPanel) SetPump(ch <-chan tea.Msg) { p.pump = ch }

// Begin сбрасывает панель и начинает новый запуск агента.
func (p *AgentPanel) Begin(task string, maxIterations int) {
	p.task = task
	p.lines = nil
	p.running = true
	p.iteration = 0
	p.tokensUsed = 0
	p.currentTool = ""
	p.approval = nil
	p.lastErr = nil
	p.finishedAt = time.Time{}
	p.durationMS = 0
	if maxIterations > 0 {
		p.maxIterations = maxIterations
	}
}

// Running — идёт ли выполнение агента.
func (p *AgentPanel) Running() bool { return p.running }

// Task — задача текущего (или последнего) запуска.
func (p *AgentPanel) Task() string { return p.task }

// LastError — ошибка завершения последнего запуска (nil при успехе).
func (p *AgentPanel) LastError() error { return p.lastErr }

// ApprovalPending — открыто ли модальное окно подтверждения.
func (p *AgentPanel) ApprovalPending() bool { return p.approval != nil }

// PendingApproval — запрос подтверждения, ожидающий решения пользователя.
func (p AgentPanel) PendingApproval() *agent.ApprovalRequest { return p.approval }

// ResolveApproval закрывает модальное окно подтверждения (решение принято).
func (p *AgentPanel) ResolveApproval() {
	if p.approval != nil {
		p.lines = append(p.lines, agentLine{kind: lineSystem,
			text: "▶ подтверждение обработано"})
		p.approval = nil
	}
}

// StatusLine — строка статуса для статус-бара:
// «[Агент работает] Итерация 5/20 | Токены: 12345».
func (p AgentPanel) StatusLine() string {
	if !p.running && p.finishedAt.IsZero() {
		return ""
	}
	state := "завершён"
	if p.running {
		state = "работает"
	}
	return fmt.Sprintf("[Агент %s] Итерация %d/%d | Токены: %d",
		state, p.iteration, p.maxIterations, p.tokensUsed)
}

// Update обрабатывает сообщения панели агента.
func (p *AgentPanel) Update(msg tea.Msg) (AgentPanel, tea.Cmd) {
	switch msg := msg.(type) {
	case agentThoughtMsg:
		p.iteration = msg.iteration
		if p.showThoughts && strings.TrimSpace(msg.text) != "" {
			p.appendLine(lineThought, fmt.Sprintf("[%d] 💭 %s", msg.iteration, msg.text))
		}

	case agentToolCallMsg:
		p.iteration = msg.iteration
		p.currentTool = msg.name
		if p.showToolCalls {
			p.appendLine(lineToolCall, fmt.Sprintf("[%d] 🔧 %s(%s) · риск: %s",
				msg.iteration, msg.name, truncRunes(msg.args, 200), msg.risk))
		}

	case agentToolResultMsg:
		kind := lineResult
		if msg.isError {
			kind = lineError
		}
		text := fmt.Sprintf("   ← %s: %s", msg.name, truncRunes(msg.output, 500))
		if msg.durationMS > 0 {
			text += fmt.Sprintf(" (%dms)", msg.durationMS)
		}
		p.appendLine(kind, text)

	case agentProgressMsg:
		if msg.iteration > 0 {
			p.iteration = msg.iteration
		}
		p.tokensUsed = msg.tokensUsed
		if msg.maxTokens > 0 {
			p.maxTokens = msg.maxTokens
		}
		if msg.maxIterations > 0 {
			p.maxIterations = msg.maxIterations
		}

	case agentApprovalMsg:
		req := msg.req
		p.approval = &req
		p.appendLine(lineApproval, fmt.Sprintf("⏸ подтверждение: %s · риск: %s",
			req.ToolName, req.Risk.String()))

	case agentDoneMsg:
		p.running = false
		p.currentTool = ""
		p.approval = nil
		p.lastErr = msg.err
		p.finishedAt = time.Now()
		if msg.result != nil {
			p.iteration = msg.result.Iterations
			p.tokensUsed = msg.result.TotalTokens
			p.durationMS = msg.result.Duration.Milliseconds()
		}
		switch {
		case msg.err == nil && msg.result != nil:
			p.appendLine(lineSystem, fmt.Sprintf("✓ завершено за %s · итераций: %d · токенов: %d",
				(time.Duration(p.durationMS) * time.Millisecond).Round(100*time.Millisecond),
				p.iteration, p.tokensUsed))
		case msg.err != nil:
			p.appendLine(lineError, "✗ "+msg.err.Error())
		}
		return *p, nil // завершение — последнее сообщение

	default:
		return *p, nil
	}
	return *p, p.nextMsgCmd()
}

// appendLine добавляет строку вывода с ограничением длины.
func (p *AgentPanel) appendLine(kind int, text string) {
	p.lines = append(p.lines, agentLine{kind: kind, text: text})
	if len(p.lines) > maxAgentLines {
		p.lines = p.lines[len(p.lines)-maxAgentLines:]
	}
}

// nextMsgCmd — команда чтения следующего сообщения из насоса раннера.
// Закрытый канал трактуется как завершение (запасной agentDoneMsg).
func (p *AgentPanel) nextMsgCmd() tea.Cmd {
	if p.pump == nil {
		return nil
	}
	pump := p.pump
	return func() tea.Msg {
		msg, ok := <-pump
		if !ok {
			return agentDoneMsg{}
		}
		return msg
	}
}

// agentLineStyle возвращает стиль строки по её виду (палитра текущей темы).
func agentLineStyle(kind int) lipgloss.Style {
	switch kind {
	case lineThought:
		return lipgloss.NewStyle().Foreground(mutedColor)
	case lineToolCall:
		return lipgloss.NewStyle().Foreground(accentColor)
	case lineResult:
		return lipgloss.NewStyle().Foreground(fgColor)
	case lineError:
		return lipgloss.NewStyle().Foreground(errorColor)
	case lineApproval:
		return lipgloss.NewStyle().Foreground(warningColor).Bold(true)
	default:
		return hintStyle
	}
}

// View отрисовывает панель агента: заголовок с задачей, прогресс, прокручиваемый
// вывод и итог. Параметры — как у BuildModel.View.
func (p AgentPanel) View(width, height int, focused bool) string {
	if width < 10 {
		width = 10
	}

	var sb strings.Builder

	// Заголовок: задача + индикатор состояния.
	title := "Агент — " + truncRunes(p.task, max(10, width-24))
	sb.WriteString(titleStyle.Render(title))
	switch {
	case p.approval != nil:
		sb.WriteString("  " + lipgloss.NewStyle().Foreground(warningColor).Bold(true).Render("⏸ подтверждение…"))
	case p.running:
		sb.WriteString("  " + runningLineStyle.Render("● работает…"))
	case !p.finishedAt.IsZero():
		if p.lastErr != nil {
			sb.WriteString("  " + failLineStyle.Render("✗ остановлен"))
		} else {
			sb.WriteString("  " + okLineStyle.Render(fmt.Sprintf("✓ готово за %s", (time.Duration(p.durationMS) * time.Millisecond).Round(100*time.Millisecond))))
		}
	}
	sb.WriteString("\n")

	// Прогресс: итерации и токены.
	progress := fmt.Sprintf("Итерация %d/%d · Токены: %d", p.iteration, p.maxIterations, p.tokensUsed)
	if p.maxTokens > 0 {
		progress += fmt.Sprintf("/%d", p.maxTokens)
	}
	sb.WriteString(hintStyle.Render("  "+progress) + "\n")

	// Область вывода: заголовок (1), прогресс (1), баннер подтверждения (0..1),
	// итог/подсказка (0..2), рамка (2).
	bodyHeight := height - 6
	if p.approval != nil {
		bodyHeight--
	}
	if !p.running && !p.finishedAt.IsZero() {
		bodyHeight-- // место под итог
	}
	if bodyHeight < 1 {
		bodyHeight = 1
	}

	if len(p.lines) == 0 && p.running {
		sb.WriteString(hintStyle.Render("  ожидание мыслей агента…"))
	} else {
		start := 0
		if len(p.lines) > bodyHeight {
			start = len(p.lines) - bodyHeight
		}
		for _, l := range p.lines[start:] {
			sb.WriteString(agentLineStyle(l.kind).Render(truncRunes(l.text, width-4)))
			sb.WriteString("\n")
		}
	}

	// Баннер ожидания подтверждения.
	if p.approval != nil {
		sb.WriteString(lipgloss.NewStyle().Foreground(warningColor).Bold(true).
			Render(truncRunes("  ⏸ Ожидает подтверждения: Enter — Approve · Esc — Reject", width-2)) + "\n")
	}

	// Итог и подсказка после завершения.
	if !p.running && !p.finishedAt.IsZero() {
		if p.lastErr != nil {
			sb.WriteString(failLineStyle.Render(truncRunes("  ✗ "+p.lastErr.Error(), width-4)))
		} else {
			sb.WriteString(okLineStyle.Render("  ✓ задача выполнена") + "\n")
		}
		sb.WriteString(hintStyle.Render("  c — вернуться в чат · agent history — история сессий"))
		sb.WriteString("\n")
	}

	// Рамка панели: акцентная при фокусе, серая иначе (общая с чатом).
	style := chatBorderStyle
	if focused {
		style = chatFocusedStyle
	}
	return style.Width(width).Render(sb.String())
}

// RenderAgentApproval отрисовывает модальное окно подтверждения операции
// (AGENT-UI-01): инструмент, аргументы, риск, объяснение и кнопки.
func RenderAgentApproval(req agent.ApprovalRequest, width int) string {
	if width < 30 {
		width = 30
	}
	inner := width - 4 // рамка + padding

	var b strings.Builder
	b.WriteString(modalTitleStyle.Render("⏸ Подтверждение операции") + "\n\n")

	add := func(label, value string) {
		if strings.TrimSpace(value) == "" {
			return
		}
		b.WriteString(hintStyle.Render("  "+label+": ") +
			messageStyle.Render(truncRunes(value, inner-len(label)-2)) + "\n")
	}
	add("Инструмент", req.ToolName)
	add("Риск", strings.ToUpper(req.Risk.String()))

	if len(req.Args) > 0 {
		if data, err := json.MarshalIndent(req.Args, "  ", "  "); err == nil {
			add("Аргументы", string(data))
		}
	}
	add("Причина", req.Reason)
	if len(req.FilesAffected) > 0 {
		add("Файлы", strings.Join(req.FilesAffected, ", "))
	}

	b.WriteString("\n")
	approve := lipgloss.NewStyle().Foreground(successColor).Bold(true).Render("[Enter] Approve")
	reject := lipgloss.NewStyle().Foreground(errorColor).Bold(true).Render("[Esc] Reject")
	b.WriteString(lipgloss.JoinHorizontal(lipgloss.Top, "  "+approve+"   "+reject) + "\n")
	b.WriteString(hintStyle.Render(fmt.Sprintf("  таймаут: %s", agent.DefaultApprovalTimeout.String())) + "\n")

	style := lipgloss.NewStyle().
		Border(lipgloss.DoubleBorder()).
		BorderForeground(warningColor).
		Background(bgColor).
		Foreground(fgColor).
		Padding(0, 2)
	return style.Render(b.String())
}

// truncRunes обрезает строку по rune-границе с многоточием.
func truncRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}
