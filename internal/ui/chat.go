package ui

import (
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

var (
	// chatBorderStyle — рамка чат-панели (серая, когда не в фокусе).
	chatBorderStyle = lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("#444444"))

	// chatFocusedStyle — рамка чат-панели в фокусе (акцентная).
	chatFocusedStyle = lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(accentColor)

	// inputStyle — строка ввода сообщения.
	inputStyle = lipgloss.NewStyle().Bold(true)

	// messageStyle — отдельное сообщение в истории чата.
	messageStyle = lipgloss.NewStyle()
)

// ChatModel — правая панель для чата с полем ввода
// и областью отображения сообщений.
type ChatModel struct {
	messages []string // история сообщений
	input    string   // текущий вводимый текст
}

// NewChat создаёт чат-панель с приветственным сообщением.
func NewChat() ChatModel {
	return ChatModel{
		messages: []string{"Добро пожаловать в workplace!"},
	}
}

// Update обрабатывает клавиши ввода, когда фокус находится на чате.
func (c *ChatModel) Update(msg tea.Msg) (ChatModel, tea.Cmd) {
	key, ok := msg.(tea.KeyMsg)
	if !ok {
		return *c, nil
	}

	switch key.String() {
	case "enter":
		// Enter — отправить сообщение, если оно непустое.
		if strings.TrimSpace(c.input) != "" {
			c.messages = append(c.messages, c.input)
			c.input = ""
		}

	case "backspace":
		// Backspace — удалить последний символ (по рунам, чтобы не ломать UTF-8).
		runes := []rune(c.input)
		if len(runes) > 0 {
			c.input = string(runes[:len(runes)-1])
		}

	default:
		// Одиночный печатаемый символ — добавляем в строку ввода.
		if s := key.String(); len(s) == 1 {
			c.input += s
		}
	}

	return *c, nil
}

// View отрисовывает чат-панель.
//
// Параметры:
//   - stage — название текущего этапа (заголовок панели);
//   - width, height — доступные размеры;
//   - focused — находится ли фокус на чате.
func (c ChatModel) View(stage string, width, height int, focused bool) string {
	if width < 10 {
		width = 10
	}

	var b strings.Builder

	// Заголовок: этап, к которому относится чат.
	b.WriteString(titleStyle.Render("Чат — "+stage))
	b.WriteString("\n")

	// Область сообщений. Оставляем место под заголовок (1),
	// строку ввода (1) и рамку (2).
	messagesHeight := height - 5
	if messagesHeight < 1 {
		messagesHeight = 1
	}

	// Берём последние сообщения, помещающиеся в область.
	start := 0
	if len(c.messages) > messagesHeight {
		start = len(c.messages) - messagesHeight
	}
	for _, m := range c.messages[start:] {
		b.WriteString(messageStyle.Render("  "+m))
		b.WriteString("\n")
	}

	// Строка ввода с курсором.
	cursor := ""
	if focused {
		cursor = lipgloss.NewStyle().Foreground(accentColor).Render("│")
	}
	b.WriteString(inputStyle.Render("› "+c.input+cursor))

	// Рамка панели: акцентная при фокусе, серая иначе.
	style := chatBorderStyle
	if focused {
		style = chatFocusedStyle
	}

	return style.Width(width).Render(b.String())
}
