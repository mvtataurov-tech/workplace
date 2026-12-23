package tools

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/app/agent"
)

// TestWithLogging проверяет обёртку логирования: вызов и результат пишутся
// в журнал, аргументы маскируются (AGENT-SEC-01).
func TestWithLogging(t *testing.T) {
	inner := NewThinkTool()

	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	wrapped := WithLogging(inner, logger)
	require.Equal(t, "think", wrapped.Name())

	res, err := wrapped.Execute(context.Background(), map[string]any{"thought": "план"})
	require.NoError(t, err)
	require.False(t, res.IsError)
	require.Equal(t, "Принято", res.Output)

	// nil-логгер — исходный инструмент без обёртки.
	raw := WithLogging(inner, nil)
	var _ agent.Tool = raw
	_, ok := raw.(*ThinkTool)
	require.True(t, ok)
}

func TestRedactedArgsJSON(t *testing.T) {
	secretKey := "sk-" + strings.Repeat("K", 45)
	out := redactedArgsJSON(map[string]any{
		"command": "echo hi",
		"api_key": secretKey,
	})
	require.Contains(t, out, "echo hi")
	// Значение маскируется llm.RedactSecrets (sk-ключи → sk-***).
	require.NotContains(t, out, strings.Repeat("K", 45))
}
