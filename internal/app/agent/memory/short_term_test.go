package memory_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/app/agent/memory"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// countingChat — mock ChatModel со счётчиком вызовов.
type countingChat struct {
	mu     sync.Mutex
	calls  int
	resp   string
	err    error
	lastIn string
}

func (c *countingChat) Chat(_ context.Context, messages []llm.Message, _ llm.ChatOptions) (*llm.Response, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	if len(messages) > 0 {
		c.lastIn = messages[len(messages)-1].Content
	}
	return &llm.Response{Content: c.resp}, c.err
}

func (c *countingChat) Calls() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

// bigMsg — сообщение, гарантированно превышающее порог в ~80 токенов.
func bigMsg(role, tag string) llm.Message {
	return llm.Message{Role: role, Content: fmt.Sprintf("%s: %s", tag, strings.Repeat("подробности шага ", 60))}
}

// --- Add / Get (AGENT-MEM-01) ---------------------------------------------------

func TestShortTermMemory_AddAndGet(t *testing.T) {
	stm := memory.NewShortTermMemory(memory.ShortTermConfig{}, nil)

	stm.Add(llm.Message{Role: "user", Content: "задача"})
	stm.Add(llm.Message{Role: "assistant", Content: "думаю"})
	stm.Add(llm.Message{Role: "tool", ToolCallID: "c1", Content: "результат"})

	require.Equal(t, 3, stm.Len())
	got := stm.Get()
	require.Len(t, got, 3)
	require.Equal(t, "user", got[0].Role)
	require.Equal(t, "assistant", got[1].Role)
	require.Equal(t, "tool", got[2].Role)

	// Get возвращает копию.
	got[0].Content = "изменено"
	require.NotEqual(t, "изменено", stm.Get()[0].Content)

	stm.Clear()
	require.Equal(t, 0, stm.Len())
	require.Empty(t, stm.Get())
	require.Equal(t, "", stm.Summary())
}

// --- SummarizeIfNeeded (mock LLM) -------------------------------------------------

func TestShortTermMemory_SummarizeIfNeeded(t *testing.T) {
	fake := &countingChat{resp: "Агент прочитал файлы и внёс правки."}
	stm := memory.NewShortTermMemory(memory.ShortTermConfig{
		MaxTokens:          100,
		KeepLastMessages:   2,
		SummarizeThreshold: 0.8,
	}, fake)

	for i := 0; i < 5; i++ {
		stm.Add(bigMsg("user", fmt.Sprintf("шаг %d", i)))
	}

	require.NoError(t, stm.SummarizeIfNeeded(context.Background(), 100))
	require.Equal(t, 1, fake.Calls())

	// Саммари + KeepLastMessages сообщений.
	got := stm.Get()
	require.Len(t, got, 3)
	require.Equal(t, "system", got[0].Role)
	require.Contains(t, got[0].Content, "Суммаризация истории")
	require.Contains(t, got[0].Content, "Агент прочитал файлы и внёс правки.")

	// В промпт суммаризации попала старая часть истории.
	require.Contains(t, fake.lastIn, "шаг 0")

	require.True(t, stm.Summarized())
	stm.ConsumeSummarized()
	require.False(t, stm.Summarized())
}

func TestShortTermMemory_SummarizeIfNeeded_BelowThreshold(t *testing.T) {
	fake := &countingChat{resp: "не должно вызываться"}
	stm := memory.NewShortTermMemory(memory.ShortTermConfig{
		MaxTokens:        1000,
		KeepLastMessages: 2,
	}, fake)

	stm.Add(llm.Message{Role: "user", Content: "короткая задача"})
	require.NoError(t, stm.SummarizeIfNeeded(context.Background(), 1000))
	require.Equal(t, 0, fake.Calls())
	require.Empty(t, stm.Summary())
}

func TestShortTermMemory_SummarizeIfNeeded_NoModel(t *testing.T) {
	stm := memory.NewShortTermMemory(memory.ShortTermConfig{
		MaxTokens:        50,
		KeepLastMessages: 1,
	}, nil)
	for i := 0; i < 3; i++ {
		stm.Add(bigMsg("user", fmt.Sprintf("шаг %d", i)))
	}
	err := stm.SummarizeIfNeeded(context.Background(), 50)
	require.Error(t, err) // суммаризация без модели — ошибка, история не потеряна
	require.Equal(t, 3, stm.Len())
}

// --- Кэширование суммаризации ------------------------------------------------------

func TestShortTermMemory_SummarizationCaching(t *testing.T) {
	fake := &countingChat{resp: "Саммари истории."}
	sum := memory.NewSummarizer(fake)
	cfg := memory.ShortTermConfig{MaxTokens: 100, KeepLastMessages: 2, SummarizeThreshold: 0.8}

	msgs := make([]llm.Message, 0, 4)
	for i := 0; i < 4; i++ {
		msgs = append(msgs, bigMsg("user", fmt.Sprintf("шаг %d", i)))
	}

	stm1 := memory.NewShortTermMemoryWithSummarizer(cfg, sum)
	for _, m := range msgs {
		stm1.Add(m)
	}
	require.NoError(t, stm1.SummarizeIfNeeded(context.Background(), 100))
	require.Equal(t, 1, fake.Calls())

	// Вторая память с тем же суммаризатором «проигрывает» ту же историю
	// (сценарий восстановления сессии): кэш — LLM не вызывается повторно.
	stm2 := memory.NewShortTermMemoryWithSummarizer(cfg, sum)
	for _, m := range msgs {
		stm2.Add(m)
	}
	require.NoError(t, stm2.SummarizeIfNeeded(context.Background(), 100))
	require.Equal(t, 1, fake.Calls())

	got := stm2.Get()
	require.Len(t, got, 3) // саммари + 2 свежих
	require.Contains(t, got[0].Content, "Саммари истории.")
}

func TestSummarizer_CacheAndErrors(t *testing.T) {
	fake := &countingChat{resp: "итог"}
	sum := memory.NewSummarizer(fake)

	first, err := sum.Summarize(context.Background(), "промпт", "контент")
	require.NoError(t, err)
	second, err := sum.Summarize(context.Background(), "промпт", "контент")
	require.NoError(t, err)
	require.Equal(t, first, second)
	require.Equal(t, 1, fake.Calls()) // второй раз — из кэша
	require.Equal(t, 1, sum.CacheLen())

	// Пустой ответ модели — ошибка.
	empty := &countingChat{resp: "   "}
	_, err = memory.NewSummarizer(empty).Summarize(context.Background(), "p", "c")
	require.Error(t, err)

	// Суммаризатор без модели.
	_, err = memory.NewSummarizer(nil).Summarize(context.Background(), "p", "c")
	require.Error(t, err)
}
