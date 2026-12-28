// Package agent реализует ядро AI-агента: интерфейс инструмента,
// реестр инструментов и ReAct-цикл (reason → act → observe) поверх
// llm.LLMProvider с Function Calling.
package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"sync"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// AttemptCompletionTool — имя встроенного инструмента завершения задачи.
// Агент обрабатывает его отдельно: реестр не содержит этот инструмент,
// но описание добавляется в список tools при каждом запросе к LLM, а вызов
// интерпретируется как финальный ответ.
const AttemptCompletionTool = "attempt_completion"

// --- JSON Schema параметров инструмента -------------------------------------

// Property — описание одного параметра инструмента в JSON Schema.
type Property struct {
	Type        string   `json:"type"` // string, integer, number, boolean
	Description string   `json:"description,omitempty"`
	Enum        []string `json:"enum,omitempty"`
	Default     any      `json:"default,omitempty"`
}

// Schema — минимальное JSON Schema описание параметров инструмента.
// Конвертируется в map[string]any (Schema.ToMap) для передачи в LLM.
type Schema struct {
	Type       string               `json:"type"`
	Properties map[string]*Property `json:"properties,omitempty"`
	Required   []string             `json:"required,omitempty"`
}

// ToMap конвертирует схему в representation, понятную OpenAI-совместимому API.
func (s Schema) ToMap() map[string]interface{} {
	if s.Type == "" {
		s.Type = "object"
	}
	b, err := json.Marshal(s)
	if err != nil {
		return map[string]interface{}{"type": s.Type}
	}
	var m map[string]interface{}
	if err := json.Unmarshal(b, &m); err != nil {
		return map[string]interface{}{"type": s.Type}
	}
	return m
}

// --- Инструмент --------------------------------------------------------------

// ToolResult — результат выполнения инструмента.
type ToolResult struct {
	// Output — текстовый вывод для LLM (observation).
	Output string `json:"output"`
	// IsError — true, если это ошибка: попадает в контекст как негативный
	// observation, но не прерывает ReAct-цикл.
	IsError bool `json:"is_error,omitempty"`
	// Risk — уровень риска выполненной операции (AGENT-SEC-01). Проставляется
	// агентом по ClassifyOperation и используется UI для отображения бейджа риска.
	Risk OperationRisk `json:"risk,omitempty"`
	// Metadata — доп. данные (например, путь файла, exit code).
	Metadata map[string]any `json:"metadata,omitempty"`
}

// Tool — инструмент AI-агента, доступный модели через Function Calling.
//
// Контракт Execute: ожидаемые ошибки уровня предметной области (файл не найден,
// совпадений нет) возвращаются как ToolResult с IsError == true; Go-ошибкой
// (error != nil) обозначаются сбои самого инструмента и некорректные аргументы.
// Агент в обоих случаях формирует observation для LLM и продолжает цикл.
type Tool interface {
	// Name — уникальное имя инструмента в snake_case (^[a-z][a-z0-9_]*$).
	Name() string
	// Description — описание для LLM (1–2 предложения).
	Description() string
	// Parameters — JSON Schema параметров аргументов.
	Parameters() Schema
	// Execute выполняет инструмент с разобранными аргументами.
	Execute(ctx context.Context, args map[string]any) (*ToolResult, error)
}

// --- Реестр инструментов ------------------------------------------------------

// reservedToolNames — имена, зарезервированные агентом: их нельзя
// зарегистрировать в реестре (иначе конфликт со встроенной логикой).
var reservedToolNames = map[string]bool{
	AttemptCompletionTool: true,
}

// toolNameRe — допустимое имя инструмента: snake_case.
var toolNameRe = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// ToolRegistry — набор инструментов агента с валидацией имён.
// Потокобезопасен (RWMutex): Register может вызываться из UI, List/Get —
// из цикла агента.
type ToolRegistry struct {
	mu    sync.RWMutex
	tools map[string]Tool
}

// NewToolRegistry создаёт пустой реестр.
func NewToolRegistry() *ToolRegistry {
	return &ToolRegistry{tools: make(map[string]Tool)}
}

// Register добавляет инструмент. Ошибки:
//   - nil-инструмент или невалидное имя (не snake_case);
//   - имя совпадает с зарезервированным (attempt_completion);
//   - имя уже занято другим инструментом.
func (r *ToolRegistry) Register(tool Tool) error {
	if tool == nil {
		return fmt.Errorf("%w: nil", ErrInvalidToolName)
	}
	name := tool.Name()
	switch {
	case name == "":
		return fmt.Errorf("%w: пустое имя", ErrInvalidToolName)
	case !toolNameRe.MatchString(name):
		return fmt.Errorf("%w: %q — ожидался snake_case", ErrInvalidToolName, name)
	case reservedToolNames[name]:
		return fmt.Errorf("%w: %q зарезервировано агентом", ErrInvalidToolName, name)
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.tools[name]; exists {
		return fmt.Errorf("%w: %q уже зарегистрирован", ErrDuplicateTool, name)
	}
	if r.tools == nil {
		r.tools = make(map[string]Tool)
	}
	r.tools[name] = tool
	return nil
}

// Get возвращает инструмент по имени.
func (r *ToolRegistry) Get(name string) (Tool, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	t, ok := r.tools[name]
	return t, ok
}

// List возвращает все инструменты, отсортированные по имени (детерминированный
// порядок для системного промпта и ToOpenAITools).
func (r *ToolRegistry) List() []Tool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	list := make([]Tool, 0, len(r.tools))
	for _, t := range r.tools {
		list = append(list, t)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name() < list[j].Name() })
	return list
}

// Len — количество зарегистрированных инструментов.
func (r *ToolRegistry) Len() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.tools)
}

// ToOpenAITools конвертирует реестр в формат Function Calling
// OpenAI-совместимого API (llm.Tool).
func (r *ToolRegistry) ToOpenAITools() []llm.Tool {
	list := r.List()
	out := make([]llm.Tool, 0, len(list))
	for _, t := range list {
		out = append(out, llm.Tool{
			Name:        t.Name(),
			Description: t.Description(),
			Parameters:  t.Parameters().ToMap(),
		})
	}
	return out
}
