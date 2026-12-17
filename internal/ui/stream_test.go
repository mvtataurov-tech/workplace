package ui

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// blockingLLM — провайдер, поток которого молчит до отмены контекста;
// фиксирует, что соединение «закрыто» (контекст отменён).
type blockingLLM struct {
	mockLLMClient
	closed chan struct{}
	opts   chan llm.ChatOptions
}

func newBlockingLLM() *blockingLLM {
	return &blockingLLM{closed: make(chan struct{}), opts: make(chan llm.ChatOptions, 4)}
}

func (b *blockingLLM) Stream(ctx context.Context, _ []llm.Message, opts llm.ChatOptions) (<-chan llm.StreamChunk, error) {
	b.opts <- opts
	ch := make(chan llm.StreamChunk)
	go func() {
		<-ctx.Done()
		close(b.closed)
		close(ch)
	}()
	return ch, nil
}

// runAll прокручивает поток до конца и возвращает последнее сообщение.
func runAll(t *testing.T, chat *ChatModel, cmd tea.Cmd) {
	t.Helper()
	for i := 0; cmd != nil && i < 1000; i++ {
		_, cmd = chat.Update(cmd())
	}
}

// fakeClock — управляемые часы для расчёта скорости.
type fakeClock struct{ t time.Time }

func (f *fakeClock) now() time.Time          { return f.t }
func (f *fakeClock) advance(d time.Duration) { f.t = f.t.Add(d) }

// --- Тесты из спецификации ---------------------------------------------------

func TestChatStreamingProgress(t *testing.T) {
	chat := NewChatPanel(&mockLLMClient{chunks: []llm.StreamChunk{
		{Content: "Привет"}, {Content: ", "}, {Content: "мир"}, {Done: true},
	}})

	cmd := chat.SendMessage("Hello")
	require.NotNil(t, cmd)
	assert.True(t, chat.IsStreaming())

	_, cmd = chat.Update(cmd()) // первый фрагмент
	assert.True(t, chat.IsStreaming())
	assert.Greater(t, chat.TokenCount(), 0)

	runAll(t, &chat, cmd)
	assert.False(t, chat.IsStreaming())
	assert.Equal(t, 3, chat.TokenCount())
	assert.Equal(t, StreamDone, chat.Progress().State)
}

func TestChatStreamingCancel(t *testing.T) {
	mock := newBlockingLLM()
	chat := NewChatPanel(mock)

	cmd := chat.SendMessage("Hello")
	require.NotNil(t, cmd)
	msgs := make(chan tea.Msg, 1)
	go func() { msgs <- cmd() }() // команда висит в ожидании первого токена

	assert.True(t, chat.IsStreaming())
	assert.True(t, chat.CancelStreaming())
	assert.False(t, chat.IsStreaming())
	assert.False(t, chat.CancelStreaming(), "повторная отмена ничего не делает")

	// Соединение закрыто, команда не зависла.
	select {
	case <-mock.closed:
	case <-time.After(2 * time.Second):
		t.Fatal("контекст запроса не отменён")
	}
	var late tea.Msg
	select {
	case late = <-msgs:
	case <-time.After(2 * time.Second):
		t.Fatal("команда чтения не вернулась после отмены")
	}

	// Запоздавший фрагмент отменённого запроса игнорируется.
	before := len(chat.messages)
	chat.Update(late)
	assert.Len(t, chat.messages, before)
	assert.Equal(t, StreamCancelled, chat.Progress().State)
	assert.True(t, chat.CanRetry())
}

// --- Расчёты ------------------------------------------------------------------

func TestStreamProgressSpeedAndETA(t *testing.T) {
	t0 := time.Unix(1000, 0)
	p := StreamProgress{
		State: StreamGenerating, Tokens: 450, Max: 1000,
		Started: t0, FirstToken: t0.Add(2 * time.Second),
	}
	now := t0.Add(20 * time.Second) // 18 с генерации

	assert.InDelta(t, 25.0, p.Speed(now), 0.01)
	eta, ok := p.ETA(now)
	require.True(t, ok)
	assert.InDelta(t, 22.0, eta.Seconds(), 0.01)

	frac, ok := p.Fraction()
	require.True(t, ok)
	assert.InDelta(t, 0.45, frac, 0.001)

	assert.Equal(t, "[Стриминг] █████████░░░░░░░░░░░ 450/1000 токенов (25 ток/сек) · ещё ~22 сек", p.BarLine(now, 20))
}

func TestStreamProgressUnknownTotal(t *testing.T) {
	t0 := time.Unix(1000, 0)
	p := StreamProgress{State: StreamGenerating, Tokens: 100, Started: t0, FirstToken: t0}
	now := t0.Add(4 * time.Second)

	_, ok := p.Fraction()
	assert.False(t, ok)
	_, ok = p.ETA(now)
	assert.False(t, ok, "без максимума времени до конца не знаем")

	line := p.BarLine(now, 20)
	assert.Contains(t, line, "100 токенов (25 ток/сек)")
	assert.NotContains(t, line, "ещё")
	assert.NotContains(t, line, "100/")
}

func TestStreamProgressNoSpeedOnFirstToken(t *testing.T) {
	t0 := time.Unix(1000, 0)
	p := StreamProgress{State: StreamGenerating, Tokens: 1, Started: t0, FirstToken: t0}
	assert.Zero(t, p.Speed(t0.Add(10*time.Millisecond)))
	assert.Equal(t, "Генерирую… (1 токенов)", p.StatusLine(t0.Add(10*time.Millisecond)))
}

func TestStreamStatusLines(t *testing.T) {
	t0 := time.Unix(1000, 0)

	waiting := StreamProgress{State: StreamWaiting, Started: t0}
	assert.Contains(t, waiting.StatusLine(t0.Add(3200*time.Millisecond)), "Думаю… (3.2 сек)")

	gen := StreamProgress{State: StreamGenerating, Tokens: 150, Started: t0, FirstToken: t0}
	assert.Equal(t, "Генерирую… (150 токенов, 25 ток/сек)", gen.StatusLine(t0.Add(6*time.Second)))

	done := StreamProgress{State: StreamDone, Tokens: 450, Started: t0, Finished: t0.Add(18 * time.Second)}
	assert.Equal(t, "Завершено (450 токенов за 18 сек)", done.StatusLine(t0.Add(time.Hour)),
		"после завершения время не идёт")

	cancelled := StreamProgress{State: StreamCancelled, Tokens: 5, Started: t0, Finished: t0.Add(2500 * time.Millisecond)}
	assert.Contains(t, cancelled.StatusLine(t0), "Отменено (5 токенов за 2.5 сек)")
	assert.Contains(t, cancelled.StatusLine(t0), "/retry")

	failed := StreamProgress{State: StreamFailed, Tokens: 7, Started: t0, Finished: t0.Add(time.Second)}
	assert.Contains(t, failed.StatusLine(t0), "Стриминг прерван")
	assert.Contains(t, failed.StatusLine(t0), "/retry")

	assert.Empty(t, StreamProgress{}.StatusLine(t0))
	assert.Empty(t, done.BarLine(t0, 20), "бар только во время генерации")
}

func TestRenderBar(t *testing.T) {
	assert.Equal(t, "░░░░", RenderBar(0, 4))
	assert.Equal(t, "██░░", RenderBar(0.5, 4))
	assert.Equal(t, "████", RenderBar(1, 4))
	assert.Equal(t, "████", RenderBar(7, 4), "значение выше 1 обрезается")
	assert.Equal(t, "░░░░", RenderBar(-1, 4))
	assert.Equal(t, "█", RenderBar(1, 0), "ширина не меньше 1")

	for ms := 0; ms < 5000; ms += 80 {
		m := renderMarquee(10, time.Duration(ms)*time.Millisecond)
		assert.Equal(t, 10, len([]rune(m)), "ширина бегущей полосы постоянна")
		assert.Equal(t, 3, strings.Count(m, barFilled))
	}
}

// --- Поведение чата -----------------------------------------------------------

func TestChatStreamingSpeedWithClock(t *testing.T) {
	clock := &fakeClock{t: time.Unix(1000, 0)}
	chat := NewChatPanel(&mockLLMClient{chunks: []llm.StreamChunk{
		{Content: "a"}, {Content: "b"}, {Content: "c"}, {Content: "d"}, {Done: true},
	}})
	chat.now = clock.now
	chat.SetMaxTokens(100)

	cmd := chat.SendMessage("hi")
	clock.advance(time.Second) // «Думаю…»
	assert.Contains(t, chat.View("Epic", 100, 30, true), "Думаю…")

	_, cmd = chat.Update(cmd())
	clock.advance(time.Second)
	_, cmd = chat.Update(cmd())
	_, cmd = chat.Update(cmd())
	clock.advance(time.Second)
	_, cmd = chat.Update(cmd()) // 4 токена, 2 с от первого

	view := chat.View("Epic", 100, 30, true)
	assert.Contains(t, view, "Генерирую… (4 токенов, 2 ток/сек)")
	assert.Contains(t, view, "[Стриминг]")
	assert.Contains(t, view, "4/100 токенов")

	runAll(t, &chat, cmd)
	assert.Contains(t, chat.View("Epic", 100, 30, true), "Завершено (4 токенов за 3.0 сек)")
}

func TestChatStreamingUsageOverridesEstimate(t *testing.T) {
	chat := NewChatPanel(&mockLLMClient{chunks: []llm.StreamChunk{
		{Content: "a"}, {Content: "b"},
		{Usage: &llm.Usage{CompletionTokens: 42}},
		{Done: true},
	}})
	runAll(t, &chat, chat.SendMessage("hi"))
	assert.Equal(t, 42, chat.TokenCount())
	assert.True(t, chat.Progress().Exact)
}

func TestChatStreamingPassesOptions(t *testing.T) {
	mock := newBlockingLLM()
	chat := NewChatPanel(mock)
	chat.SetMaxTokens(500)
	chat.SetStreamUsage(true)

	cmd := chat.SendMessage("hi")
	go cmd()
	select {
	case got := <-mock.opts:
		assert.Equal(t, 500, got.MaxTokens)
		assert.True(t, got.StreamUsage)
	case <-time.After(2 * time.Second):
		t.Fatal("запрос не дошёл до провайдера")
	}
	chat.CancelStreaming()
}

func TestChatStreamingErrorMidStreamAndRetry(t *testing.T) {
	boom := errors.New("connection reset")
	mock := &mockLLMClient{chunks: []llm.StreamChunk{
		{Content: "часть "}, {Content: "ответа"}, {Done: true, Err: boom},
	}}
	chat := NewChatPanel(mock)
	runAll(t, &chat, chat.SendMessage("вопрос"))

	assert.False(t, chat.IsStreaming())
	assert.True(t, chat.CanRetry())
	last := chat.messages[len(chat.messages)-1].Content
	assert.Contains(t, last, "часть ответа", "полученная часть сохраняется")
	assert.Contains(t, last, "Стриминг прерван")
	assert.Contains(t, last, "connection reset")
	assert.Contains(t, chat.View("Epic", 100, 30, true), "/retry")

	// Повтор: успешный ответ, вопрос не дублируется.
	mock.chunks = []llm.StreamChunk{{Content: "целый ответ"}, {Done: true}}
	cmd := chat.Retry()
	require.NotNil(t, cmd)
	assert.True(t, chat.IsStreaming())
	runAll(t, &chat, cmd)

	require.Len(t, chat.messages, 2)
	assert.Equal(t, "вопрос", chat.messages[0].Content)
	assert.Equal(t, "целый ответ", chat.messages[1].Content)
	assert.False(t, chat.CanRetry())
	assert.Nil(t, chat.Retry(), "повторять больше нечего")
}

func TestChatStreamingStartErrorCanRetry(t *testing.T) {
	chat := NewChatPanel(&mockLLMClient{err: errors.New("dial tcp: refused")})
	runAll(t, &chat, chat.SendMessage("hi"))
	assert.Contains(t, chat.messages[len(chat.messages)-1].Content, "Ошибка")
	assert.True(t, chat.CanRetry())
	assert.Equal(t, StreamFailed, chat.Progress().State)
}

func TestChatCancelKeepsPartialText(t *testing.T) {
	chat := NewChatPanel(&mockLLMClient{chunks: []llm.StreamChunk{
		{Content: "раз"}, {Content: "два"}, {Done: true},
	}})
	cmd := chat.SendMessage("hi")
	_, cmd = chat.Update(cmd())
	require.NotNil(t, cmd)

	assert.True(t, chat.CancelStreaming())
	assert.Equal(t, "раз", chat.messages[len(chat.messages)-1].Content)
	assert.False(t, chat.streaming)

	chat.Update(cmd()) // «два» от отменённого запроса
	assert.Equal(t, "раз", chat.messages[len(chat.messages)-1].Content)
	assert.Equal(t, 1, chat.TokenCount())

	// Повтор убирает и вопрос, и обрывок ответа.
	require.NotNil(t, chat.Retry())
	assert.Len(t, chat.messages, 1)
}

func TestChatClearResetsProgress(t *testing.T) {
	chat := NewChatPanel(&mockLLMClient{chunks: []llm.StreamChunk{{Content: "x"}, {Done: true}}})
	runAll(t, &chat, chat.SendMessage("hi"))
	require.True(t, chat.Clear())
	assert.Equal(t, StreamIdle, chat.Progress().State)
	assert.Zero(t, chat.TokenCount())
}

// --- Приложение ---------------------------------------------------------------

func TestAppCtrlCCancelsStreamingInsteadOfQuit(t *testing.T) {
	mock := newBlockingLLM()
	app, _, _ := newHotkeyApp(t, DefaultConfig())
	app.chat = NewChatPanel(mock)
	app.focus = FocusChat

	cmd := app.chat.SendMessage("hi")
	go cmd()
	require.True(t, app.chat.IsStreaming())

	_, quit := app.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	assert.False(t, isQuit(quit), "первый Ctrl+C только отменяет стриминг")
	assert.False(t, app.chat.IsStreaming())
	select {
	case <-mock.closed:
	case <-time.After(2 * time.Second):
		t.Fatal("соединение не закрыто")
	}

	_, quit = app.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	assert.True(t, isQuit(quit), "без стриминга Ctrl+C выходит")
}

func TestAppStreamTickLifecycle(t *testing.T) {
	app, _, _ := newHotkeyApp(t, DefaultConfig())
	app.chat = NewChatPanel(newBlockingLLM())
	app.focus = FocusChat

	cmd := app.chat.SendMessage("hi")
	go cmd()

	assert.NotNil(t, app.withStreamTick(nil), "таймер стартует вместе с запросом")
	assert.True(t, app.streamTicking)
	assert.Nil(t, app.withStreamTick(nil), "второй таймер не запускается")

	_, next := app.Update(streamTickMsg{})
	assert.NotNil(t, next, "пока идёт запрос, таймер продолжается")

	app.chat.CancelStreaming()
	_, next = app.Update(streamTickMsg{})
	assert.Nil(t, next, "после отмены таймер останавливается")
	assert.False(t, app.streamTicking)
}

func TestAppRetryCommand(t *testing.T) {
	app, _, _ := newHotkeyApp(t, DefaultConfig())
	mock := &mockLLMClient{chunks: []llm.StreamChunk{{Content: "ok"}, {Done: true}}}
	app.chat = NewChatPanel(mock)

	sendChat(t, app, "/retry")
	assert.Contains(t, lastSystemMessage(app), "Нечего повторять")

	app.chat.Clear()
	cmd := app.chat.SendMessage("вопрос")
	_, _ = app.chat.Update(cmd())
	app.chat.CancelStreaming()

	for _, c := range []string{"/retry", "повторить"} {
		sendChat(t, app, c)
		assert.True(t, app.chat.IsStreaming(), c)
		app.chat.CancelStreaming()
	}
}

func TestAppViewShowsProgressBar(t *testing.T) {
	app, _, _ := newHotkeyApp(t, DefaultConfig())
	mock := &mockLLMClient{chunks: []llm.StreamChunk{{Content: "a"}, {Content: "b"}, {Done: true}}}
	app.chat = NewChatPanel(mock)
	app.chat.SetMaxTokens(1000)
	app.focus = FocusChat

	cmd := app.chat.SendMessage("hi")
	app.Update(cmd())
	view := app.View()
	assert.Contains(t, view, "[Стриминг]")
	assert.Contains(t, view, "/1000 токенов")
}

func TestStatusLineReasoning(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	p := StreamProgress{State: StreamWaiting, Started: t0, ReasoningRunes: 120}
	assert.Contains(t, p.StatusLine(t0.Add(2*time.Second)), "Рассуждаю… (120 симв.")
	p.ReasoningRunes = 0
	assert.Contains(t, p.StatusLine(t0.Add(2*time.Second)), "Думаю…")
}

func TestChatReasoningCountedButNotShown(t *testing.T) {
	chat := NewChatPanel(&mockLLMClient{chunks: []llm.StreamChunk{
		{Reasoning: "думаю"}, {Reasoning: " долго"}, {Content: "Ответ"}, {Done: true, FinishReason: "stop"},
	}})
	cmd := chat.SendMessage("hi")
	_, cmd = chat.Update(cmd()) // первый фрагмент рассуждений
	assert.Equal(t, 5, chat.Progress().ReasoningRunes)
	assert.Equal(t, StreamWaiting, chat.Progress().State, "пока идут рассуждения — ответа ещё нет")
	runAll(t, &chat, cmd)

	msgs := chat.messages
	assert.Equal(t, "Ответ", msgs[len(msgs)-1].Content, "рассуждения не попадают в чат")
	assert.Equal(t, 1, chat.TokenCount())
}

func TestChatLimitExhaustedShowsError(t *testing.T) {
	chat := NewChatPanel(&mockLLMClient{chunks: []llm.StreamChunk{
		{Reasoning: "думаю"}, {Done: true, FinishReason: "length", Err: llm.ErrLimitExhausted},
	}})
	runAll(t, &chat, chat.SendMessage("hi"))
	msgs := chat.messages
	assert.Contains(t, msgs[len(msgs)-1].Content, "лимит токенов исчерпан")
	assert.Equal(t, StreamFailed, chat.Progress().State)
}
