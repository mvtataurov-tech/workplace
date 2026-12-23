package memory

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// ChatModel — узкий интерфейс модели для служебных вызовов (суммаризация,
// извлечение знаний): только обычный Chat. Удовлетворяется llm.LLMProvider.
type ChatModel interface {
	Chat(ctx context.Context, messages []llm.Message, opts llm.ChatOptions) (*llm.Response, error)
}

// Промпты суммаризации.
const (
	// HistorySummarizePrompt — суммаризация истории сессии (AGENT-MEM-01).
	HistorySummarizePrompt = `Суммаризируй историю работы AI-агента над задачей.\
Сохрани: цель задачи, ключевые решения и выводы, изменённые файлы,
незавершённые шаги и важные промежуточные результаты. Пиши компактно`

	// ToolOutputSummarizePrompt — суммаризация вывода инструмента (AGENT-MEM-06).
	ToolOutputSummarizePrompt = `Суммаризируй вывод инструмента, сохранив ключевую информацию:\
существующие файлы и сущности, результаты команд, ошибки и коды возврата,
числа и пути. Не добавляй рассуждений — только сжатое изложение фактов.`
)

// Summarizer — суммаризатор текста/истории через LLM с кэшем результатов:
// повторный запрос с тем же промптом и контентом не дёргает модель, а берёт
// ответ из кэша по SHA-256. Потокобезопасен.
type Summarizer struct {
	model ChatModel

	mu    sync.Mutex
	cache map[string]string // hash(prompt+content) → саммари
}

// NewSummarizer создаёт суммаризатор; model может быть nil (тогда Summarize
// вернёт ошибку — вызывающий код трактует её как «суммаризация недоступна»).
func NewSummarizer(model ChatModel) *Summarizer {
	return &Summarizer{model: model, cache: make(map[string]string)}
}

// Summarize возвращает саммари контента по промпту. Результат кэшируется
// по хэшу пары (prompt, content): одинаковая история суммаризируется один раз.
func (s *Summarizer) Summarize(ctx context.Context, prompt, content string) (string, error) {
	if s == nil || s.model == nil {
		return "", fmt.Errorf("memory: суммаризатор без модели")
	}

	key := cacheKey(prompt, content)
	s.mu.Lock()
	cached, ok := s.cache[key]
	s.mu.Unlock()
	if ok {
		return cached, nil
	}

	resp, err := s.model.Chat(ctx, []llm.Message{
		{Role: "system", Content: prompt},
		{Role: "user", Content: content},
	}, llm.ChatOptions{})
	if err != nil {
		return "", fmt.Errorf("memory: суммаризация LLM: %w", err)
	}
	summary := strings.TrimSpace(resp.Content)
	if summary == "" {
		return "", fmt.Errorf("memory: суммаризация вернула пустой ответ")
	}

	s.mu.Lock()
	if s.cache == nil {
		s.cache = make(map[string]string)
	}
	s.cache[key] = summary
	s.mu.Unlock()
	return summary, nil
}

// CacheLen — размер кэша (для тестов и метрик).
func (s *Summarizer) CacheLen() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.cache)
}

// cacheKey — SHA-256 по конкатенации частей с разделителем \x00.
func cacheKey(parts ...string) string {
	h := sha256.New()
	for i, p := range parts {
		if i > 0 {
			_, _ = h.Write([]byte{0})
		}
		_, _ = h.Write([]byte(p))
	}
	return hex.EncodeToString(h.Sum(nil))
}
