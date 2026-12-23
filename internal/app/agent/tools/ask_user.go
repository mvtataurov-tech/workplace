package tools

import (
	"context"
	"fmt"

	"github.com/mvtataurov-tech/workplace/internal/app/agent"
)

// AskUserTool — блокирующий запрос подтверждения у пользователя (AGENT-08).
// Ответ приходит через callback ConfirmUser, который связывает инструмент
// с UI (TUI/Web): агент ждёт ответа в текущем шаге ReAct-цикла.
type AskUserTool struct {
	// Confirm задаёт вопрос и получает ответ; второй возврат — признак
	// «пользователь подтвердил» (false при отмене/отклонении).
	Confirm func(question string) (string, bool)
}

// NewAskUserTool создаёт инструмент запроса подтверждения.
func NewAskUserTool(confirm func(question string) (string, bool)) *AskUserTool {
	return &AskUserTool{Confirm: confirm}
}

// Name — имя инструмента.
func (t *AskUserTool) Name() string { return "ask_user" }

// Description — описание для LLM.
func (t *AskUserTool) Description() string {
	return "Задаёт вопрос пользователю и ждёт ответа. Используй перед опасными " +
		"операциями (перезапись файлов, изменяющие состояние команды). Параметр: question."
}

// Parameters — JSON Schema аргументов.
func (t *AskUserTool) Parameters() agent.Schema {
	return agent.Schema{
		Type: "object",
		Properties: map[string]*agent.Property{
			"question": {Type: "string", Description: "Вопрос пользователю"},
		},
		Required: []string{"question"},
	}
}

// Execute блокирующе запрашивает подтверждение у пользователя.
func (t *AskUserTool) Execute(ctx context.Context, args map[string]any) (*agent.ToolResult, error) {
	question, err := argString(args, "question")
	if err != nil {
		return nil, err
	}
	if t.Confirm == nil {
		return &agent.ToolResult{
			Output:  "ask_user: пользователь не подключён (callback подтверждения не задан).",
			IsError: true,
		}, nil
	}

	answer, confirmed := t.Confirm(question)
	if !confirmed {
		return &agent.ToolResult{
			Output: fmt.Sprintf("Пользователь отклонил или отменил запрос. Вопрос был: %s", question),
		}, nil
	}
	output := answer
	if output == "" {
		output = "(пользователь подтвердил без комментария)"
	}
	return &agent.ToolResult{
		Output:   output,
		Metadata: map[string]any{"question": question},
	}, nil
}
