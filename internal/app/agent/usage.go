// AGENT-SEC-07: защита от злоупотреблений — лимиты токенов и стоимости сессии.
//
// UsageGuard накапливает счётчики токенов и стоимости по ответам LLM. При
// превышении лимита агент ставит сессию на паузу (останавливает ReAct-цикл)
// и уведомляет пользователя через callback OnUsageLimit.
package agent

import "sync"

// UsageSnapshot — счётчики использования ресурсов сессии.
type UsageSnapshot struct {
	PromptTokens     int     `json:"prompt_tokens"`
	CompletionTokens int     `json:"completion_tokens"`
	TotalTokens      int     `json:"total_tokens"`
	CostUSD          float64 `json:"cost_usd"`
}

// UsageGuard — потокобезопасный счётчик лимитов сессии. Значение лимита 0
// означает «без ограничения» по соответствующему измерению.
type UsageGuard struct {
	mu         sync.Mutex
	maxTokens  int
	maxCostUSD float64

	prompt     int
	completion int
	cost       float64
}

// NewUsageGuard создаёт страж лимитов: maxTokens — суммарный лимит токенов
// (0 → без лимита), maxCostUSD — лимит стоимости в USD (0 → без лимита).
func NewUsageGuard(maxTokens int, maxCostUSD float64) *UsageGuard {
	return &UsageGuard{maxTokens: maxTokens, maxCostUSD: maxCostUSD}
}

// Add учитывает токены очередного ответа LLM.
func (g *UsageGuard) Add(promptTokens, completionTokens int) {
	if promptTokens < 0 {
		promptTokens = 0
	}
	if completionTokens < 0 {
		completionTokens = 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.prompt += promptTokens
	g.completion += completionTokens
}

// SetCost устанавливает накопленную стоимость сессии в USD (если провайдер
// её сообщает).
func (g *UsageGuard) SetCost(costUSD float64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.cost = costUSD
}

// AddCost прибавляет стоимость очередного ответа.
func (g *UsageGuard) AddCost(costUSD float64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.cost += costUSD
}

// MaxTokens — настроенный лимит токенов (0 → без лимита).
func (g *UsageGuard) MaxTokens() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.maxTokens
}

// Snapshot возвращает текущие счётчики.
func (g *UsageGuard) Snapshot() UsageSnapshot {
	g.mu.Lock()
	defer g.mu.Unlock()
	return UsageSnapshot{
		PromptTokens:     g.prompt,
		CompletionTokens: g.completion,
		TotalTokens:      g.prompt + g.completion,
		CostUSD:          g.cost,
	}
}

// Exceeded — исчерпан ли лимит (токены или стоимость). Вызывается агентом после
// каждого ответа LLM; при true цикл останавливается и пользователь уведомляется.
func (g *UsageGuard) Exceeded() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.maxTokens > 0 && g.prompt+g.completion >= g.maxTokens {
		return true
	}
	if g.maxCostUSD > 0 && g.cost >= g.maxCostUSD {
		return true
	}
	return false
}
