package memory

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// ShortTermMemory — краткосрочная память текущей сессии (AGENT-MEM-01):
// история сообщений для LLM с суммаризацией при переполнении контекста.
//
// Стратегия суммаризации: если оценка токенов истории превышает
// maxTokens*SummarizeThreshold, старая часть заменяется одним саммари
// (системное сообщение), а последние KeepLastMessages сообщений сохраняются
// без изменений. Саммаризация кэшируется в Summarizer по хэшу
// «предыдущее саммари + суммаризируемая часть», поэтому повторный запрос
// для той же истории не дёргает LLM.
//
// Потокобезопасна (RWMutex-семантика через Mutex): Add вызывается из цикла
// агента, Get — из инструментов memory_recall и сборки контекста.
type ShortTermMemory struct {
	mu   sync.Mutex
	cfg  ShortTermConfig
	sum  *Summarizer
	msgs []llm.Message

	summary    string // текущее саммари старой части истории
	summarized bool   // флаг: последняя SummarizeIfNeeded заменила историю
}

// NewShortTermMemory создаёт краткосрочную память; пустые параметры cfg
// заполняются значениями по умолчанию, model может быть nil (суммаризация
// тогда вернёт ошибку при переполнении).
func NewShortTermMemory(cfg ShortTermConfig, model ChatModel) *ShortTermMemory {
	return NewShortTermMemoryWithSummarizer(cfg, NewSummarizer(model))
}

// NewShortTermMemoryWithSummarizer — вариант с внешним суммаризатором:
// несколько экземпляров памяти могут разделять один кэш суммаризации
// (например, при восстановлении сессии).
func NewShortTermMemoryWithSummarizer(cfg ShortTermConfig, sum *Summarizer) *ShortTermMemory {
	return &ShortTermMemory{cfg: cfg.WithDefaults(), sum: sum}
}

// Add добавляет сообщение в историю сессии.
func (m *ShortTermMemory) Add(msg llm.Message) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.msgs = append(m.msgs, msg)
}

// Get возвращает историю для LLM: саммари первой системным сообщением
// (если было суммаризировано) плюс сообщения. Копия — вызывающий код может
// безопасно менять срез.
func (m *ShortTermMemory) Get() []llm.Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.getLocked()
}

// getLocked — снимок истории без захвата блокировки; вызывается только
// при уже удерживаемом m.mu (sync.Mutex не реентерабельный).
func (m *ShortTermMemory) getLocked() []llm.Message {
	out := make([]llm.Message, 0, len(m.msgs)+1)
	if m.summary != "" {
		out = append(out, llm.Message{
			Role:    "system",
			Content: "[Суммаризация истории сессии]\n" + m.summary,
		})
	}
	return append(out, m.msgs...)
}

// Len — количество сообщений истории (без саммари).
func (m *ShortTermMemory) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.msgs)
}

// Clear очищает историю и саммари (новая сессия).
func (m *ShortTermMemory) Clear() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.msgs = nil
	m.summary = ""
	m.summarized = false
}

// Summarized — true, если последний вызов SummarizeIfNeeded заменил старую
// часть истории саммари (агент использует флаг для пересборки messages).
func (m *ShortTermMemory) Summarized() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.summarized
}

// ConsumeSummarized сбрасывает флаг Summarized после обработки.
func (m *ShortTermMemory) ConsumeSummarized() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.summarized = false
}

// Summary — текущее саммари истории (пусто, если суммаризации не было).
func (m *ShortTermMemory) Summary() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.summary
}

// SummarizeIfNeeded суммаризирует историю при превышении бюджета контекста:
// limit — максимум токенов на историю (0 → cfg.MaxTokens). Если оценка
// токенов не превышает limit*SummarizeThreshold или все сообщения уже
// входят в «свежий хвост» — no-op. Иначе старая часть (всё кроме последних
// KeepLastMessages) сжимается в саммари через LLM (с кэшем) и заменяется
// системным сообщением; предыдущее саммари учитывается при повторных вызовах.
func (m *ShortTermMemory) SummarizeIfNeeded(ctx context.Context, maxTokens int) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	limit := maxTokens
	if limit <= 0 {
		limit = m.cfg.MaxTokens
	}
	threshold := int(float64(limit) * m.cfg.SummarizeThreshold)
	if CountTokens(m.getLocked()) <= threshold {
		return nil
	}

	keep := m.cfg.KeepLastMessages
	if len(m.msgs) <= keep {
		// Все сообщения — «свежие»: компактовать нечего.
		return nil
	}

	split := len(m.msgs) - keep
	old := m.msgs[:split]

	text := renderHistory(old)
	if m.summary != "" {
		// Инкрементальная суммаризация: предыдущее саммари + новые старые сообщения.
		text = "Предыдущее саммари:\n" + m.summary + "\n\nНовые сообщения:\n" + text
	}

	summary, err := m.sum.Summarize(ctx, HistorySummarizePrompt, text)
	if err != nil {
		return fmt.Errorf("memory: суммаризация истории: %w", err)
	}

	m.summary = summary
	m.msgs = append([]llm.Message(nil), m.msgs[split:]...)
	m.summarized = true
	return nil
}

// renderHistory — текстовое представление сообщений для промпта суммаризации.
func renderHistory(msgs []llm.Message) string {
	var sb strings.Builder
	for _, msg := range msgs {
		fmt.Fprintf(&sb, "%s: %s\n", msg.Role, truncateRunes(msg.Content, 4000))
	}
	return sb.String()
}

// truncateRunes обрезает строку по rune-границе.
func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
