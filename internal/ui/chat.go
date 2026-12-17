package ui

import (
	"context"
	"strings"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// maxInputRunes — максимальная длина строки ввода (защита от
// бесконечного набора; edge case с очень длинными сообщениями).
const maxInputRunes = 1024

// llmChunkMsg — сообщение bubbletea с фрагментом потокового ответа LLM.
type llmChunkMsg struct {
	chunk llm.StreamChunk
}

// ChatModel — правая панель для чата: поле ввода, история сообщений
// и интеграция с LLM-клиентом (стриминг ответа по фрагментам).
type ChatModel struct {
	client    llm.LLMProvider        // клиент LLM для запросов
	messages  []llm.Message          // история сообщений за сессию
	input     string                 // текущий вводимый текст
	stream    <-chan llm.StreamChunk // активный поток ответа (nil, если нет запроса)
	loading   bool                   // идёт ли запрос к LLM
	streaming bool                   // идёт ли стриминг ответа
	replies   int                    // сколько ответов LLM получено за сессию
	lastReply string                 // последний завершённый ответ LLM (для сохранения артефакта)
}

// NewChatPanel создаёт чат-панель с указанным LLM-клиентом.
func NewChatPanel(client llm.LLMProvider) ChatModel {
	return ChatModel{client: client}
}

// InputText возвращает текущий текст строки ввода.
// Используется App для распознавания команд (например, «утверждаю»).
func (c ChatModel) InputText() string {
	return c.input
}

// ClearInput очищает строку ввода. Вызывается App после обработки
// chat-команды («утверждаю», «build …», «ci …», справка), чтобы
// команда не оставалась в поле ввода.
func (c *ChatModel) ClearInput() {
	c.input = ""
}

// Loading сообщает, идёт ли запрос к LLM (ответ ещё не получен целиком).
func (c ChatModel) Loading() bool { return c.loading }

// LastReply возвращает последний завершённый ответ LLM.
func (c ChatModel) LastReply() string { return c.lastReply }

// Clear очищает историю чата, строку ввода и сохранённый ответ.
// Во время запроса к LLM очистка не выполняется (возвращает false),
// чтобы не потерять приходящий ответ.
func (c *ChatModel) Clear() bool {
	if c.loading {
		return false
	}
	c.messages = nil
	c.input = ""
	c.lastReply = ""
	return true
}

// AddSystemMessage добавляет служебное сообщение в историю чата
// (результат утверждения этапа, справки, ошибки и т.п.).
func (c *ChatModel) AddSystemMessage(text string) {
	c.messages = append(c.messages, llm.Message{Role: "assistant", Content: text})
}

// SendMessage добавляет сообщение пользователя в историю и запускает
// запрос к LLM. Возвращает команду bubbletea, которая открывает поток
// и доставляет первый фрагмент ответа (или ошибку).
func (c *ChatModel) SendMessage(text string) tea.Cmd {
	text = strings.TrimSpace(text)

	// Пустое сообщение или ответ ещё генерируется — игнорируем.
	if text == "" || c.loading {
		return nil
	}

	c.messages = append(c.messages, llm.Message{Role: "user", Content: text})
	c.input = ""
	c.loading = true

	// Снимок истории на момент отправки — его увидит LLM.
	history := append([]llm.Message(nil), c.messages...)

	return func() tea.Msg {
		chunks, err := c.client.Stream(context.Background(), history, llm.ChatOptions{})
		if err != nil {
			// Ошибка запуска стрима (сеть, API) — вернём её как чанк.
			return llmChunkMsg{chunk: llm.StreamChunk{Done: true, Err: err}}
		}

		c.stream = chunks // сохраняем канал для чтения следующих фрагментов

		chunk, ok := <-chunks
		if !ok {
			return llmChunkMsg{chunk: llm.StreamChunk{Done: true}}
		}
		return llmChunkMsg{chunk: chunk}
	}
}

// nextChunkCmd — команда чтения следующего фрагмента из активного потока.
func (c *ChatModel) nextChunkCmd() tea.Cmd {
	return func() tea.Msg {
		chunk, ok := <-c.stream
		if !ok {
			return llmChunkMsg{chunk: llm.StreamChunk{Done: true}}
		}
		return llmChunkMsg{chunk: chunk}
	}
}

// isPrintableKey — является ли строка клавиши одним печатаемым
// символом (любая раскладка, UTF-8):
//   - ровно одна руна (НЕ байт: «ж» — 2 байта, но 1 руна);
//   - не control-символ (< 0x20; пробел 0x20 разрешён).
//
// Специальные клавиши bubbletea («up», «enter», «tab») дают
// многосимвольные строки и отсеиваются первой проверкой.
func isPrintableKey(s string) bool {
	if utf8.RuneCountInString(s) != 1 {
		return false
	}
	r, _ := utf8.DecodeRuneInString(s)
	return r >= 0x20
}

// Update обрабатывает сообщения чат-панели: клавиши ввода и фрагменты
// потокового ответа LLM.
func (c *ChatModel) Update(msg tea.Msg) (ChatModel, tea.Cmd) {
	switch msg := msg.(type) {
	case llmChunkMsg:
		return c.handleChunk(msg.chunk)

	case tea.KeyMsg:
		switch msg.String() {
		case "enter":
			// Enter — отправить сообщение и запросить ответ LLM.
			cmd := c.SendMessage(c.input)
			return *c, cmd

		case "backspace":
			// Backspace — удалить последний символ (по рунам, UTF-8 safe).
			runes := []rune(c.input)
			if len(runes) > 0 {
				c.input = string(runes[:len(runes)-1])
			}

		default:
			// Одиночный печатаемый символ — добавляем в строку ввода.
			// Длина проверяется в рунах, а не в байтах, поэтому работает
			// любая раскладка (кириллица, немецкие умлауты и т.д.).
			if s := msg.String(); isPrintableKey(s) && len([]rune(c.input)) < maxInputRunes {
				c.input += s
			}
		}
	}

	return *c, nil
}

// handleChunk обрабатывает фрагмент потокового ответа LLM:
// дописывает текст в сообщение ассистента, показывает ошибки,
// завершает стриминг по чанку Done.
func (c *ChatModel) handleChunk(chunk llm.StreamChunk) (ChatModel, tea.Cmd) {
	// --- Ошибка стрима: показываем её прямо в чате ---
	if chunk.Err != nil {
		c.loading = false
		c.streaming = false
		c.stream = nil

		errText := "⚠ Ошибка: " + chunk.Err.Error()
		if len(c.messages) > 0 && c.messages[len(c.messages)-1].Role == "assistant" {
			// Дописываем ошибку к уже начатому ответу.
			i := len(c.messages) - 1
			c.messages[i].Content += "\n" + errText
		} else {
			c.messages = append(c.messages, llm.Message{Role: "assistant", Content: errText})
		}
		return *c, nil
	}

	// --- Первый фрагмент: создаём пустое сообщение ассистента ---
	if !c.streaming {
		c.messages = append(c.messages, llm.Message{Role: "assistant"})
		c.streaming = true
	}

	// Дописываем текст фрагмента в последнее сообщение.
	if chunk.Content != "" && len(c.messages) > 0 {
		i := len(c.messages) - 1
		c.messages[i].Content += chunk.Content
	}

	// --- Поток завершён ---
	if chunk.Done {
		wasStreaming := c.streaming
		c.loading = false
		c.streaming = false
		c.stream = nil

		// Завершённый ответ запоминаем для сохранения в артефакт.
		if wasStreaming && len(c.messages) > 0 {
			if last := c.messages[len(c.messages)-1]; last.Role == "assistant" && last.Content != "" {
				c.lastReply = last.Content
				c.replies++
			}
		}

		// Пустой ответ — убираем пустое сообщение ассистента.
		if len(c.messages) > 0 && c.messages[len(c.messages)-1].Role == "assistant" &&
			c.messages[len(c.messages)-1].Content == "" {
			c.messages = c.messages[:len(c.messages)-1]
		}
		return *c, nil
	}

	// Ждём следующий фрагмент.
	return *c, c.nextChunkCmd()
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
	b.WriteString(titleStyle.Render("Чат — " + stage))
	b.WriteString("\n")

	// Область сообщений. Оставляем место под заголовок (1),
	// строку ввода (1) и рамку (2).
	messagesHeight := height - 5
	if messagesHeight < 1 {
		messagesHeight = 1
	}

	// Пустая история — подсказка.
	if len(c.messages) == 0 && !c.loading {
		b.WriteString(hintStyle.Render("  Введите сообщение и нажмите Enter (help — справка)"))
		b.WriteString("\n")
	} else {
		// Берём последние сообщения, помещающиеся в область.
		start := 0
		if len(c.messages) > messagesHeight {
			start = len(c.messages) - messagesHeight
		}

		for i, m := range c.messages[start:] {
			// Метка автора сообщения.
			label := "AI"
			labelStyle := assistantLabelStyle
			if m.Role == "user" {
				label = "Вы"
				labelStyle = userLabelStyle
			}

			content := m.Content

			// Курсор стриминга в конце последнего сообщения ассистента.
			isLast := start+i == len(c.messages)-1
			if c.streaming && isLast && m.Role == "assistant" {
				content += lipgloss.NewStyle().Foreground(accentColor).Render("▌")
			}

			b.WriteString(labelStyle.Render(label) + "  ")
			b.WriteString(messageStyle.Render(content))
			b.WriteString("\n")
		}
	}

	// Индикатор загрузки: LLM думает (первый фрагмент ещё не пришёл).
	if c.loading && !c.streaming {
		b.WriteString(hintStyle.Render("  AI думает…"))
		b.WriteString("\n")
	}

	// Строка ввода с курсором.
	cursor := ""
	if focused {
		cursor = lipgloss.NewStyle().Foreground(accentColor).Render("│")
	}
	b.WriteString(inputStyle.Render("› " + c.input + cursor))

	// Рамка панели: акцентная при фокусе, серая иначе.
	style := chatBorderStyle
	if focused {
		style = chatFocusedStyle
	}

	return style.Width(width).Render(b.String())
}
