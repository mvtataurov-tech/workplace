package tools

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/mvtataurov-tech/workplace/internal/app/agent"
)

// CompletionState — потокобезопасное хранилище результата завершения задачи.
// AttemptCompletionTool записывает в него summary и список изменённых файлов;
// вызывающий код (агент, UI) читает через Get после окончания ReAct-цикла.
type CompletionState struct {
	mu      sync.Mutex
	done    bool
	summary string
	files   []string
}

// NewCompletionState создаёт пустое состояние завершения.
func NewCompletionState() *CompletionState { return &CompletionState{} }

// Set фиксирует результат завершения (последний вызов побеждает).
func (s *CompletionState) Set(summary string, files []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.done = true
	s.summary = summary
	s.files = files
}

// Get возвращает зафиксированный результат и признак завершения.
func (s *CompletionState) Get() (summary string, files []string, done bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.summary, s.files, s.done
}

// AttemptCompletionTool — сигнал завершения задачи (AGENT-COMP-01).
//
// Имя attempt_completion зарезервировано ядром агента (agent.AttemptCompletionTool):
// ReAct-цикл интерпретирует вызов как финальный ответ и не ищет инструмент
// в реестре. Инструмент даёт типизированную схему параметров (summary,
// files_changed) и потокобезопасное хранилище результата (CompletionState),
// из которого агент/UI достаёт summary и список изменённых файлов для
// AgentResult.
type AttemptCompletionTool struct {
	State *CompletionState
}

// NewAttemptCompletionTool создаёт инструмент с собственным состоянием.
func NewAttemptCompletionTool() *AttemptCompletionTool {
	return &AttemptCompletionTool{State: NewCompletionState()}
}

// Name — имя инструмента (совпадает с зарезервированным именем ядра).
func (t *AttemptCompletionTool) Name() string { return agent.AttemptCompletionTool }

// Description — описание для LLM.
func (t *AttemptCompletionTool) Description() string {
	return "Завершает задачу и возвращает итоговый ответ. Параметры: summary — краткое резюме " +
		"проделанной работы; files_changed — список изменённых файлов от корня проекта (необязательно). " +
		"Вызывай, когда задача полностью решена."
}

// Parameters — JSON Schema аргументов.
func (t *AttemptCompletionTool) Parameters() agent.Schema {
	return agent.Schema{
		Type: "object",
		Properties: map[string]*agent.Property{
			"summary":       {Type: "string", Description: "Резюме проделанной работы"},
			"files_changed": {Type: "array", Description: "Изменённые файлы от корня проекта (необязательно)"},
		},
		Required: []string{"summary"},
	}
}

// Execute фиксирует результат завершения.
func (t *AttemptCompletionTool) Execute(ctx context.Context, args map[string]any) (*agent.ToolResult, error) {
	if t.State == nil {
		return nil, fmt.Errorf("tools: attempt_completion: CompletionState не задан")
	}

	// summary (или совместимость с ключом result ядра).
	_, hasSummary := args["summary"]
	_, hasResult := args["result"]
	if !hasSummary && !hasResult {
		return nil, fmt.Errorf("tools: аргумент %q обязателен", "summary")
	}
	summary := ""
	for _, key := range []string{"summary", "result"} {
		if s, e := argString(args, key); e == nil && strings.TrimSpace(s) != "" {
			summary = strings.TrimSpace(s)
			break
		}
	}
	if summary == "" {
		return &agent.ToolResult{
			Output:  "attempt_completion: пустой summary — опиши, что сделано",
			IsError: true,
		}, nil
	}

	files, _ := argStringSlice(args, "files_changed")
	t.State.Set(summary, files)

	output := fmt.Sprintf("Задача завершена: %s", summary)
	return &agent.ToolResult{
		Output: output,
		Metadata: map[string]any{
			"summary":       summary,
			"files_changed": len(files),
		},
	}, nil
}
