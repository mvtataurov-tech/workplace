package memory_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/app/agent/memory"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

func TestEstimateTokens(t *testing.T) {
	require.Equal(t, 0, memory.EstimateTokens(""))
	require.GreaterOrEqual(t, memory.EstimateTokens("hello world"), 2)
	// Непустая строка — минимум 1 токен.
	require.Equal(t, 1, memory.EstimateTokens("а"))

	// Кириллица «дороже» латиницы при равном числе символов.
	cyr := memory.EstimateTokens(strings.Repeat("привет", 20))
	lat := memory.EstimateTokens(strings.Repeat("privet", 20))
	require.Greater(t, cyr, lat)
}

func TestCountTokens(t *testing.T) {
	msgs := []llm.Message{
		{Role: "system", Content: "инструкция"},
		{Role: "user", Content: "задача"},
	}
	total := memory.CountTokens(msgs)
	require.Greater(t, total,
		memory.EstimateTokens("инструкция")+memory.EstimateTokens("задача")) // накладные расходы
	require.Equal(t, 0, memory.CountTokens(nil))
}

func TestTruncateTokens(t *testing.T) {
	// Короче лимита — как есть.
	require.Equal(t, "hello", memory.TruncateTokens("hello", 100))

	long := strings.Repeat("a", 4000)
	out := memory.TruncateTokens(long, 100)
	require.True(t, strings.HasSuffix(out, "…"))
	require.LessOrEqual(t, memory.EstimateTokens(out), 105) // допуск на маркер
}
