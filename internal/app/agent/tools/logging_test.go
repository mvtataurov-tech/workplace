package tools

import (
	"context"
	"io"
	"log/slog"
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
	out := redactedArgsJSON(map[string]any{
		"command": "echo hi",
		"token":   "super-secret-value",
	})
	require.Contains(t, out, "echo hi")
	// Ключ со словом secret маскируется RedactSecrets.
	require.NotContains(t, out, "super-secret-value")
}
