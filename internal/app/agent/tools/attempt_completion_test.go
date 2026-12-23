package tools

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/app/agent"
)

// --- attempt_completion (AGENT-COMP-01) --------------------------------------------------------

func TestAttemptCompletion_ReturnsResult(t *testing.T) {
	tool := NewAttemptCompletionTool()

	res, err := tool.Execute(context.Background(), map[string]any{
		"summary":       "Реализован инструмент shell_exec",
		"files_changed": []any{"internal/app/agent/tools/shell_exec.go", "doc/agent-tools.md"},
	})
	require.NoError(t, err)
	require.False(t, res.IsError)
	require.Contains(t, res.Output, "Задача завершена")

	// Состояние доступно вызывающему коду (агенту/UI) для AgentResult.
	summary, files, done := tool.State.Get()
	require.True(t, done)
	require.Equal(t, "Реализован инструмент shell_exec", summary)
	require.Equal(t, []string{
		"internal/app/agent/tools/shell_exec.go",
		"doc/agent-tools.md",
	}, files)

	// Пустой summary — предметная ошибка (цикл не прерывается).
	fresh := NewAttemptCompletionTool()
	res, err = fresh.Execute(context.Background(), map[string]any{"summary": "  "})
	require.NoError(t, err)
	require.True(t, res.IsError)

	// Отсутствует summary — Go-ошибка.
	_, err = fresh.Execute(context.Background(), map[string]any{})
	require.Error(t, err)
}

func TestAttemptCompletion_ReservedName(t *testing.T) {
	// Имя совпадает с зарезервированным именем ядра; RegisterAll пропускает его.
	tool := NewAttemptCompletionTool()
	require.Equal(t, agent.AttemptCompletionTool, tool.Name())

	reg := agent.NewToolRegistry()
	require.Error(t, reg.Register(tool)) // прямая регистрация отклоняется
	require.NoError(t, RegisterAll(reg, tool))
	require.Equal(t, 0, reg.Len())
}

// --- think (AGENT-THINK-01) ------------------------------------------------------------------------

func TestThink_Tool(t *testing.T) {
	tool := NewThinkTool()

	res, err := tool.Execute(context.Background(), map[string]any{
		"thought": "Сначала посмотрю git status, потом прочитаю требования.",
	})
	require.NoError(t, err)
	require.False(t, res.IsError)
	require.Equal(t, "Принято", res.Output)

	// Отсутствует thought — Go-ошибка.
	_, err = tool.Execute(context.Background(), map[string]any{})
	require.Error(t, err)
}
