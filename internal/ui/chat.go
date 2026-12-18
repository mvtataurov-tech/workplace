package ui

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// maxInputRunes — максимальная длина строки ввода (защита от
// бесконечного набора; edge case с очень длинными сообщениями).
const maxInputRunes = 1024

// MaxRenderedMessages — сколько сообщений истории рендерить за кадр
// (прагматичная виртуализация). lipgloss-стилизация каждого сообщения —
// основная стоимость кадра: на истории в 100+ сообщений стилизация всего
// среза даёт input lag. Рендерятся только последние N; при усечении сверху
// показывается faint-заглушка (см. historyHintStyle). Лимит можно переопределить
// через SetMaxRenderedMessages.
const MaxRenderedMessages = 50

// llmChunkMsg — сообщение bubbletea с фрагментом потокового ответа LLM.
//
// gen — номер запроса: фрагменты отменённого или устаревшего запроса
// отбрасываются. stream — канал, из которого пришёл фрагмент (нужен для
// чтения следующих). Нулевые значения допустимы (фрагмент без привязки к
// запросу, например в тестах).
type llmChunkMsg struct {
	chunk  llm.StreamChunk
	gen    int
	stream <-chan llm.StreamChunk
}

// streamTickMsg — периодическое сообщение для перерисовки индикатора
// (секундомер, скорость, бегущая полоса) между фрагментами ответа.
type streamTickMsg struct{}

// streamTickInterval — период перерисовки индикатора стриминга.
const streamTickInterval = 200 * time.Millisecond

// streamTick возвращает команду, доставляющую streamTickMsg.
func streamTick() tea.Cmd {
	return tea.Tick(streamTickInterval, func(time.Time) tea.Msg { return streamTickMsg{} })
}

// EnvStreamUsage — переменная окружения: «1»/«true» просит у сервера точное
// число токенов ответа (stream_options.include_usage). Выключено по умолчанию:
// не все OpenAI-совместимые серверы поддерживают параметр.
const EnvStreamUsage = "WORKPLACE_LLM_STREAM_USAGE"

// isRetryCommand — распознаёт команду повтора запроса.
func isRetryCommand(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "/retry", "retry", "повторить", "/повторить":
		return true
	}
	return false
}

// statusNotice — потокобезопасное хранилище последнего статуса LLM-клиента
// (повтор, ожидание лимита, обрезка контекста, смена модели, ответ из кэша).
// Пишется из горутины запроса, читается при отрисовке (её запускает
// периодический таймер индикатора).
type statusNotice struct {
	mu   sync.Mutex
	text string
}

func (n *statusNotice) set(text string) {
	n.mu.Lock()
	n.text = text
	n.mu.Unlock()
}

func (n *statusNotice) get() string {
	if n == nil {
		return ""
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.text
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

	// Стриминг: отмена, прогресс, повтор.
	ctx         context.Context    // контекст текущего запроса
	cancel      context.CancelFunc // отмена текущего запроса (закрывает соединение)
	gen         int                // номер текущего запроса; растёт при отправке и отмене
	progress    StreamProgress     // состояние индикатора
	maxTokens   int                // ожидаемый максимум токенов ответа (0 — неизвестен)
	streamUsage bool               // просить у сервера точное число токенов
	canRetry    bool               // последний запрос прерван и его можно повторить
	now         func() time.Time   // источник времени (подменяется в тестах)

	// Кэш и повторы LLM.
	notice     *statusNotice   // последний статус клиента (retry / лимит / кэш)
	cacheTags  func() []string // теги кэша текущего запроса (этап); nil — без тегов
	beforeSend func()          // хук перед отправкой (синхронизация кэша с артефактами)
	skipCache  bool            // следующий запрос — в обход кэша (/retry)

	// Блок валидации ИИ-Архитектора: вердикт StageValidator последнего
	// утверждения/проверки этапа; рисуется выделенной рамкой над строками
	// статуса (nil — валидаций ещё не было).
	validation *ValidationMessage

	// maxRendered — лимит рендеримых сообщений истории за кадр
	// (0 — значение по умолчанию MaxRenderedMessages). Виртуализация:
	// стилизуются только последние N сообщений.
	maxRendered int
}

// clock возвращает текущее время (с учётом подмены в тестах).
func (c ChatModel) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

// SetMaxTokens задаёт ожидаемый максимум токенов ответа: от него зависит
// заполнение прогресс-бара и оценка времени до завершения. Он же
// передаётся в запрос как лимит ответа. 0 — не ограничивать.
func (c *ChatModel) SetMaxTokens(n int) {
	if n < 0 {
		n = 0
	}
	c.maxTokens = n
}

// SetStreamUsage включает запрос точного числа токенов у сервера.
func (c *ChatModel) SetStreamUsage(on bool) { c.streamUsage = on }

// SetMaxRenderedMessages задаёт число сообщений истории, рендеримых за кадр
// (прагматичная виртуализация; настраиваемость для конфигов/TUI). 0 или
// отрицательное значение — вернуться к MaxRenderedMessages по умолчанию.
func (c *ChatModel) SetMaxRenderedMessages(n int) { c.maxRendered = n }

// SetCacheTags задаёт функцию, возвращающую теги кэша запроса (этап),
// чтобы ответы инвалидировались при изменении артефактов.
func (c *ChatModel) SetCacheTags(f func() []string) { c.cacheTags = f }

// SetBeforeSend задаёт хук, вызываемый перед каждым запросом к LLM.
func (c *ChatModel) SetBeforeSend(f func()) { c.beforeSend = f }

// Notice возвращает последний статус LLM-клиента («Превышен лимит, ждем 5 сек.»).
func (c ChatModel) Notice() string { return c.notice.get() }

// IsStreaming сообщает, что запрос к LLM идёт: от отправки сообщения до
// завершения, отмены или ошибки (включая ожидание первого токена).
func (c ChatModel) IsStreaming() bool { return c.loading }

// TokenCount — число токенов ответа, полученных в текущем (или последнем)
// запросе. Без usage от сервера это оценка: один фрагмент потока ≈ один токен.
func (c ChatModel) TokenCount() int { return c.progress.Tokens }

// Progress возвращает копию состояния индикатора.
func (c ChatModel) Progress() StreamProgress { return c.progress }

// CanRetry сообщает, можно ли повторить прерванный запрос.
func (c ChatModel) CanRetry() bool { return c.canRetry && !c.loading }

// AddValidation сохраняет вердикт ИИ-валидатора этапа: он отображается
// выделенным блоком с рамкой над строками статуса (см. RenderValidationBlock),
// а не обычным сообщением истории.
func (c *ChatModel) AddValidation(v ValidationMessage) { c.validation = &v }

// LatestValidation возвращает последний вердикт ИИ-валидатора этапа
// (nil, если валидаций ещё не было).
func (c ChatModel) LatestValidation() *ValidationMessage { return c.validation }

// CancelStreaming прерывает текущий запрос: отменяет контекст (HTTP-
// соединение закрывается, горутина чтения завершается), оставляет уже
// полученную часть ответа и предлагает повторить. Возвращает false,
// если запроса не было.
func (c *ChatModel) CancelStreaming() bool {
	if !c.loading {
		return false
	}
	if c.cancel != nil {
		c.cancel()
		c.cancel = nil
	}
	c.gen++ // фрагменты отменённого запроса больше не принимаются

	// Пустое сообщение ассистента (ничего не успело прийти) убираем.
	if c.streaming && len(c.messages) > 0 {
		if last := c.messages[len(c.messages)-1]; last.Role == "assistant" && last.Content == "" {
			c.messages = c.messages[:len(c.messages)-1]
		}
	}

	c.loading = false
	c.streaming = false
	c.stream = nil
	c.canRetry = true
	c.progress.State = StreamCancelled
	c.progress.Finished = c.clock()
	return true
}

// Retry повторяет прерванный (отменённый или упавший) запрос: последнее
// сообщение пользователя и всё, что после него, убираются из истории,
// после чего сообщение отправляется заново.
func (c *ChatModel) Retry() tea.Cmd {
	if c.loading || !c.canRetry {
		return nil
	}
	for i := len(c.messages) - 1; i >= 0; i-- {
		if c.messages[i].Role == "user" {
			text := c.messages[i].Content
			c.messages = c.messages[:i]
			c.canRetry = false
			c.skipCache = true // повтор нужен ради нового ответа, не кэшированного
			return c.SendMessage(text)
		}
	}
	return nil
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
	c.canRetry = false
	c.validation = nil
	c.progress = StreamProgress{}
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
	c.streaming = false
	c.canRetry = false
	if c.beforeSend != nil {
		c.beforeSend()
	}
	notice := &statusNotice{}
	c.notice = notice

	// Контекст создаём синхронно: CancelStreaming должен работать сразу
	// после SendMessage, ещё до выполнения возвращаемой команды.
	ctx, cancel := context.WithCancel(context.Background())
	c.ctx, c.cancel = ctx, cancel
	c.gen++
	gen := c.gen

	now := c.clock()
	c.progress = StreamProgress{State: StreamWaiting, Max: c.maxTokens, Started: now}

	// Снимок истории и зависимостей на момент отправки — замыкание не
	// обращается к c, чтобы не гоняться с обновлением модели.
	history := append([]llm.Message(nil), c.messages...)
	client := c.client
	opts := llm.ChatOptions{
		MaxTokens:   c.maxTokens,
		StreamUsage: c.streamUsage,
		NoCache:     c.skipCache,
		OnEvent:     func(e llm.Event) { notice.set(e.Message()) },
	}
	if c.cacheTags != nil {
		opts.CacheTags = c.cacheTags()
	}
	c.skipCache = false

	return func() tea.Msg {
		chunks, err := client.Stream(ctx, history, opts)
		if err != nil {
			// Ошибка запуска стрима (сеть, API) — вернём её как чанк.
			return llmChunkMsg{gen: gen, chunk: llm.StreamChunk{Done: true, Err: err}}
		}
		return readChunk(ctx, gen, chunks)
	}
}

// readChunk блокирующе читает следующий фрагмент потока; при отмене
// контекста возвращает ошибку отмены (сообщение будет отброшено по gen).
func readChunk(ctx context.Context, gen int, chunks <-chan llm.StreamChunk) tea.Msg {
	select {
	case <-ctx.Done():
		return llmChunkMsg{gen: gen, stream: chunks, chunk: llm.StreamChunk{Done: true, Err: ctx.Err()}}
	case chunk, ok := <-chunks:
		if !ok {
			return llmChunkMsg{gen: gen, stream: chunks, chunk: llm.StreamChunk{Done: true}}
		}
		return llmChunkMsg{gen: gen, stream: chunks, chunk: chunk}
	}
}

// nextChunkCmd — команда чтения следующего фрагмента из активного потока.
func (c *ChatModel) nextChunkCmd() tea.Cmd {
	stream, gen := c.stream, c.gen
	ctx := c.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	return func() tea.Msg { return readChunk(ctx, gen, stream) }
}

// isPrintableKey — является ли строка клавиши одним печатаемым символом (любая раскладка, UTF-8):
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
		// Фрагменты отменённого или устаревшего запроса игнорируем.
		if msg.gen != 0 && msg.gen != c.gen {
			return *c, nil
		}
		if msg.stream != nil {
			c.stream = msg.stream
		}
		return c.handleChunk(msg.chunk)

	case streamTickMsg:
		// Сообщение нужно только для перерисовки: View считает время сам.
		return *c, nil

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
	now := c.clock()

	// --- Ошибка стрима: показываем её прямо в чате ---
	if chunk.Err != nil {
		hadText := c.streaming && len(c.messages) > 0 && c.messages[len(c.messages)-1].Content != ""
		c.finishRequest()
		c.canRetry = true
		c.progress.State = StreamFailed
		c.progress.Finished = now

		errText := "⚠ Ошибка: " + chunk.Err.Error()
		if hadText {
			errText = "⚠ Стриминг прерван: " + chunk.Err.Error()
		}
		if len(c.messages) > 0 && c.messages[len(c.messages)-1].Role == "assistant" {
			// Дописываем ошибку к уже начатому ответу.
			i := len(c.messages) - 1
			if c.messages[i].Content == "" {
				c.messages[i].Content = errText
			} else {
				c.messages[i].Content += "\n" + errText
			}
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

	if chunk.Cached {
		c.notice.set("ответ из кэша")
	}

	// Рассуждения модели в чат не выводятся, но прогресс их учитывает.
	if chunk.Reasoning != "" {
		c.progress.ReasoningRunes += utf8.RuneCountInString(chunk.Reasoning)
	}

	// Точное число токенов от сервера заменяет оценку.
	if chunk.Usage != nil && chunk.Usage.CompletionTokens > 0 {
		c.progress.Tokens = chunk.Usage.CompletionTokens
		c.progress.Exact = true
	}

	// Дописываем текст фрагмента в последнее сообщение.
	if chunk.Content != "" && len(c.messages) > 0 {
		i := len(c.messages) - 1
		c.messages[i].Content += chunk.Content

		if c.progress.FirstToken.IsZero() {
			c.progress.FirstToken = now
		}
		c.progress.State = StreamGenerating
		if !c.progress.Exact {
			c.progress.Tokens++ // один фрагмент потока ≈ один токен
		}
	}

	// --- Поток завершён ---
	if chunk.Done {
		wasStreaming := c.streaming
		c.finishRequest()
		c.progress.State = StreamDone
		c.progress.Finished = now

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

// finishRequest сбрасывает признаки активного запроса и освобождает
// контекст (после завершения cancel безопасен и закрывает соединение,
// если оно ещё живо).
func (c *ChatModel) finishRequest() {
	if c.cancel != nil {
		c.cancel()
		c.cancel = nil
	}
	c.ctx = nil
	c.loading = false
	c.streaming = false
	c.stream = nil
}

// statusLines возвращает строки индикатора над полем ввода: статус и, во время генерации, прогресс-бар. Окончание запроса показывается до следующего сообщения.
func (c ChatModel) statusLines(width int) []string {
	if c.progress.State == StreamIdle {
		return nil
	}
	now := c.clock()
	var lines []string
	switch c.progress.State {
	case StreamDone:
		lines = append(lines, okLineStyle.Render(c.progress.StatusLine(now)))
	case StreamCancelled, StreamFailed:
		lines = append(lines, failLineStyle.Render(c.progress.StatusLine(now)))
	default:
		lines = append(lines, runningLineStyle.Render(c.progress.StatusLine(now)))
	}
	if bar := c.progress.BarLine(now, barWidthFor(width)); bar != "" {
		lines = append(lines, runningLineStyle.Render(bar))
	}
	if n := c.notice.get(); n != "" {
		lines = append(lines, hintStyle.Render("ℹ "+n))
	}
	return lines
}

// barWidthFor выбирает ширину полосы: 20 ячеек, на узких панелях — 10.
func barWidthFor(width int) int {
	if width < 70 {
		return 10
	}
	return 20
}

// renderLimit возвращает эффективный лимит рендеримых сообщений истории:
// переопределение модели (SetMaxRenderedMessages) либо MaxRenderedMessages.
func (c ChatModel) renderLimit() int {
	if c.maxRendered > 0 {
		return c.maxRendered
	}
	return MaxRenderedMessages
}

// View отрисовывает чат-панель.
//
// Параметры:
//   - stage — название текущего этапа (заголовок панели);
//   - width, height — доступные размеры;
//   - focused — находится ли фокус на чате.
//
// Производительность: до применения lipgloss-стилей история срезается
// до последних renderLimit() сообщений (прагматичная виртуализация) и
// дополнительно до строк, помещающихся в область. При усечении сверху
// рисуется faint-заглушка с числом скрытых сообщений.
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
	status := c.statusLines(width)
	messagesHeight := height - 5 - len(status)
	if messagesHeight < 1 {
		messagesHeight = 1
	}

	// Пустая история — подсказка.
	if len(c.messages) == 0 && !c.loading {
		b.WriteString(hintStyle.Render("  Введите сообщение и нажмите Enter (help — справка)"))
		b.WriteString("\n")
	} else {
		// Прагматичная виртуализация: стилизуются только последние N
		// сообщений истории (иначе lipgloss на 100+ сообщениях даёт lag).
		limit := c.renderLimit()
		start := 0
		if len(c.messages) > limit {
			start = len(c.messages) - limit
		}
		// Из окна виртуализации берём последние сообщения, помещающиеся
		// в область (окно никогда не шире вьюпорта — логика «последние
		// строки» сохраняется, скролл/стриминг работают как раньше).
		if len(c.messages)-start > messagesHeight {
			start = len(c.messages) - messagesHeight
		}

		// Заглушка усечённой истории: пользователь видит, что сверху есть ещё сообщения.
		if start > 0 {
			hint := fmt.Sprintf("⋮ Показаны последние %d из %d сообщений. Используйте /clear для очистки истории.", len(c.messages)-start, len(c.messages))
			b.WriteString(historyHintStyle.Render(hint))
			b.WriteString("\n")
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

	// Вердикт ИИ-Архитектора и Валидатора — выделенный блок с рамкой
	// (цвет зависит от stage_passed и validation_score), а не обычное сообщение.
	if c.validation != nil {
		b.WriteString(RenderValidationBlock(*c.validation, width-4))
		b.WriteString("\n")
	}

	// Статус и прогресс-бар стриминга (ожидание, генерация, итог).
	for _, line := range status {
		b.WriteString("  " + line)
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
