package tools

import (
	"context"
	"fmt"

	"github.com/mvtataurov-tech/workplace/internal/app/agent"
)

// ThinkTool — явное рассуждение агента перед действием (AGENT-THINK-01).
// Ничего не выполняет: возвращает «Принято», чтобы модель могла зафиксировать
// длинную цепочку размышлений отдельным шагом без побочных эффектов.
type ThinkTool struct{}

// NewThinkTool создаёт инструмент think.
func NewThinkTool() *ThinkTool { return &ThinkTool{} }

// Name — имя инструмента.
func (t *ThinkTool) Name() string { return "think" }

// Description — описание для LLM.
func (t *ThinkTool) Description() string {
	return "Позволяет агенту явно рассуждать перед следующим действием: зафиксировать план, " +
		"промежуточные выводы или выбор стратегии. Ничего не выполняет — результат всегда «Принято»."
}

// Parameters — JSON Schema аргументов.
func (t *ThinkTool) Parameters() agent.Schema {
	return agent.Schema{
		Type: "object",
		Properties: map[string]*agent.Property{
			"thought": {Type: "string", Description: "Текст рассуждения"},
		},
		Required: []string{"thought"},
	}
}

// Execute принимает рассуждение (пустой результат для LLM).
func (t *ThinkTool) Execute(ctx context.Context, args map[string]any) (*agent.ToolResult, error) {
	if _, err := argString(args, "thought"); err != nil {
		return nil, err
	}
	return &agent.ToolResult{Output: "Принято"}, nil
}
