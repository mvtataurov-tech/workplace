package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/mvtataurov-tech/workplace/internal/app/agent"
	"github.com/mvtataurov-tech/workplace/internal/app/agent/memory"
)

// --- memory_store -------------------------------------------------------------------

// MemoryStoreTool — сохранение знания в долгосрочную память (AGENT-MEM-03).
type MemoryStoreTool struct {
	ltm memory.LongTermMemory
}

// NewMemoryStoreTool создаёт инструмент memory_store.
func NewMemoryStoreTool(ltm memory.LongTermMemory) *MemoryStoreTool {
	return &MemoryStoreTool{ltm: ltm}
}

// Name — имя инструмента.
func (t *MemoryStoreTool) Name() string { return "memory_store" }

// Description — описание для LLM.
func (t *MemoryStoreTool) Description() string {
	return "Сохраняет знание в долгосрочную память агента (переживает сессии): ключ, текст факта и необязательные теги. Используй для решений, версий, требований к окружению и особенностей проекта."
}

// Parameters — JSON Schema аргументов.
func (t *MemoryStoreTool) Parameters() agent.Schema {
	return agent.Schema{
		Type: "object",
		Properties: map[string]*agent.Property{
			"key":     {Type: "string", Description: "Уникальный ключ записи, например stack/go или decisions/auth"},
			"content": {Type: "string", Description: "Текст знания (одну-две фразы)"},
			"tags":    {Type: "array", Description: "Необязательные теги для поиска"},
		},
		Required: []string{"key", "content"},
	}
}

// Execute сохраняет запись в долгосрочную память.
func (t *MemoryStoreTool) Execute(_ context.Context, args map[string]any) (*agent.ToolResult, error) {
	key, err := argString(args, "key")
	if err != nil {
		return nil, err
	}
	content, err := argString(args, "content")
	if err != nil {
		return nil, err
	}

	var metadata map[string]any
	if tags, ok := args["tags"].([]any); ok && len(tags) > 0 {
		tagList := make([]string, 0, len(tags))
		for _, v := range tags {
			if s, ok := v.(string); ok && s != "" {
				tagList = append(tagList, s)
			}
		}
		if len(tagList) > 0 {
			metadata = map[string]any{"tags": tagList}
		}
	}

	if err := t.ltm.Store(key, content, metadata); err != nil {
		return nil, fmt.Errorf("memory_store: %w", err)
	}
	return &agent.ToolResult{Output: "Сохранено в долгосрочную память: " + key}, nil
}

// --- memory_search --------------------------------------------------------------------

// MemorySearchTool — поиск по долгосрочной памяти (AGENT-MEM-03).
type MemorySearchTool struct {
	ltm memory.LongTermMemory
}

// NewMemorySearchTool создаёт инструмент memory_search.
func NewMemorySearchTool(ltm memory.LongTermMemory) *MemorySearchTool {
	return &MemorySearchTool{ltm: ltm}
}

// Name — имя инструмента.
func (t *MemorySearchTool) Name() string { return "memory_search" }

// Description — описание для LLM.
func (t *MemorySearchTool) Description() string {
	return "Ищет знания в долгосрочной памяти агента по текстовому запросу; возвращает совпавшие записи с ключами и релевантностью."
}

// Parameters — JSON Schema аргументов.
func (t *MemorySearchTool) Parameters() agent.Schema {
	return agent.Schema{
		Type: "object",
		Properties: map[string]*agent.Property{
			"query": {Type: "string", Description: "Поисковый запрос"},
			"limit": {Type: "integer", Description: "Максимум результатов (по умолчанию 5)"},
		},
		Required: []string{"query"},
	}
}

// Execute выполняет поиск.
func (t *MemorySearchTool) Execute(_ context.Context, args map[string]any) (*agent.ToolResult, error) {
	query, err := argString(args, "query")
	if err != nil {
		return nil, err
	}
	limit := 5
	if n, ok := argInt(args, "limit"); ok && n > 0 {
		limit = n
	}

	entries, err := t.ltm.Search(query, limit)
	if err != nil {
		return nil, fmt.Errorf("memory_search: %w", err)
	}
	if len(entries) == 0 {
		return &agent.ToolResult{Output: "Совпадений не найдено."}, nil
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "Найдено записей: %d\n", len(entries))
	for _, e := range entries {
		fmt.Fprintf(&sb, "- %s (%.2f): %s\n", e.Key, e.Score, cutRunes(e.Content, 300))
	}
	return &agent.ToolResult{Output: strings.TrimRight(sb.String(), "\n")}, nil
}

// --- memory_list ----------------------------------------------------------------------

// MemoryListTool — список всех записей долгосрочной памяти (AGENT-MEM-03).
type MemoryListTool struct {
	ltm memory.LongTermMemory
}

// NewMemoryListTool создаёт инструмент memory_list.
func NewMemoryListTool(ltm memory.LongTermMemory) *MemoryListTool {
	return &MemoryListTool{ltm: ltm}
}

// Name — имя инструмента.
func (t *MemoryListTool) Name() string { return "memory_list" }

// Description — описание для LLM.
func (t *MemoryListTool) Description() string {
	return "Возвращает список всех записей долгосрочной памяти агента (ключ, дата, текст), недавние первыми."
}

// Parameters — JSON Schema аргументов.
func (t *MemoryListTool) Parameters() agent.Schema {
	return agent.Schema{Type: "object"}
}

// Execute возвращает все записи (недавние первыми).
func (t *MemoryListTool) Execute(_ context.Context, _ map[string]any) (*agent.ToolResult, error) {
	entries, err := t.ltm.List()
	if err != nil {
		return nil, fmt.Errorf("memory_list: %w", err)
	}
	if len(entries) == 0 {
		return &agent.ToolResult{Output: "Долгосрочная память пуста."}, nil
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "Записей в памяти: %d\n", len(entries))
	for _, e := range entries {
		fmt.Fprintf(&sb, "- %s (%s): %s\n", e.Key, e.CreatedAt.Format("2006-01-02"), cutRunes(e.Content, 200))
	}
	return &agent.ToolResult{Output: strings.TrimRight(sb.String(), "\n")}, nil
}

// --- memory_delete ----------------------------------------------------------------------

// MemoryDeleteTool — удаление записи долгосрочной памяти (AGENT-MEM-03).
type MemoryDeleteTool struct {
	ltm memory.LongTermMemory
}

// NewMemoryDeleteTool создаёт инструмент memory_delete.
func NewMemoryDeleteTool(ltm memory.LongTermMemory) *MemoryDeleteTool {
	return &MemoryDeleteTool{ltm: ltm}
}

// Name — имя инструмента.
func (t *MemoryDeleteTool) Name() string { return "memory_delete" }

// Description — описание для LLM.
func (t *MemoryDeleteTool) Description() string {
	return "Удаляет запись из долгосрочной памяти агента по ключу (устаревшие или неверные знания)."
}

// Parameters — JSON Schema аргументов.
func (t *MemoryDeleteTool) Parameters() agent.Schema {
	return agent.Schema{
		Type: "object",
		Properties: map[string]*agent.Property{
			"key": {Type: "string", Description: "Ключ записи"},
		},
		Required: []string{"key"},
	}
}

// Execute удаляет запись; отсутствующий ключ — негативный observation.
func (t *MemoryDeleteTool) Execute(_ context.Context, args map[string]any) (*agent.ToolResult, error) {
	key, err := argString(args, "key")
	if err != nil {
		return nil, err
	}
	if derr := t.ltm.Delete(key); derr != nil {
		if errors.Is(derr, memory.ErrMemoryNotFound) {
			return &agent.ToolResult{
				Output:  fmt.Sprintf("%v. Проверь ключ через memory_list.", derr),
				IsError: true,
			}, nil
		}
		return nil, fmt.Errorf("memory_delete: %w", derr)
	}
	return &agent.ToolResult{Output: "Удалено из долгосрочной памяти: " + key}, nil
}

// --- memory_recall ----------------------------------------------------------------------

// MemoryRecallTool — контекст текущей сессии из краткосрочной памяти (AGENT-MEM-03).
type MemoryRecallTool struct {
	stm *memory.ShortTermMemory
}

// NewMemoryRecallTool создаёт инструмент memory_recall.
func NewMemoryRecallTool(stm *memory.ShortTermMemory) *MemoryRecallTool {
	return &MemoryRecallTool{stm: stm}
}

// Name — имя инструмента.
func (t *MemoryRecallTool) Name() string { return "memory_recall" }

// Description — описание для LLM.
func (t *MemoryRecallTool) Description() string {
	return "Возвращает историю текущей сессии из краткосрочной памяти агента (с саммари, если история суммаризировалась): что уже делалось и какие были результаты."
}

// Parameters — JSON Schema аргументов.
func (t *MemoryRecallTool) Parameters() agent.Schema {
	return agent.Schema{
		Type: "object",
		Properties: map[string]*agent.Property{
			"last": {Type: "integer", Description: "Сколько последних сообщений вернуть (по умолчанию 20)"},
		},
	}
}

// Execute возвращает историю сессии.
func (t *MemoryRecallTool) Execute(_ context.Context, args map[string]any) (*agent.ToolResult, error) {
	if t.stm == nil || t.stm.Len() == 0 {
		return &agent.ToolResult{Output: "Краткосрочная память пуста."}, nil
	}
	last := 20
	if n, ok := argInt(args, "last"); ok && n > 0 {
		last = n
	}

	messages := t.stm.Get()
	if len(messages) > last {
		messages = messages[len(messages)-last:]
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "История сессии (последних %d сообщений):\n", len(messages))
	for _, m := range messages {
		role := m.Role
		if m.ToolCallID != "" {
			role = "tool:" + m.ToolCallID
		}
		fmt.Fprintf(&sb, "- [%s] %s\n", role, cutRunes(m.Content, 500))
	}
	return &agent.ToolResult{Output: strings.TrimRight(sb.String(), "\n")}, nil
}

// --- Сборка набора ---------------------------------------------------------------------

// NewMemoryTools собирает инструменты памяти (AGENT-MEM-03): memory_store,
// memory_search, memory_list и memory_delete — при заданной долгосрочной
// памяти; memory_recall — при заданной краткосрочной.
func NewMemoryTools(ltm memory.LongTermMemory, stm *memory.ShortTermMemory) []agent.Tool {
	var out []agent.Tool
	if ltm != nil {
		out = append(out,
			NewMemoryStoreTool(ltm),
			NewMemorySearchTool(ltm),
			NewMemoryListTool(ltm),
			NewMemoryDeleteTool(ltm),
		)
	}
	if stm != nil {
		out = append(out, NewMemoryRecallTool(stm))
	}
	return out
}

// cutRunes обрезает строку по rune-границе с маркером усечения.
func cutRunes(s string, n int) string {
	r := []rune(strings.ReplaceAll(s, "\n", " "))
	if len(r) <= n {
		return string(r)
	}
	return string(r[:n]) + "…"
}
