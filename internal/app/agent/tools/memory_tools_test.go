package tools_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/app/agent"
	agenttools "github.com/mvtataurov-tech/workplace/internal/app/agent/tools"
	"github.com/mvtataurov-tech/workplace/internal/app/agent/memory"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// TestMemoryTools_StoreAndSearch — интеграционный прогон всех инструментов
// памяти (AGENT-MEM-03) через ToolRegistry на реальной FileBasedMemory.
func TestMemoryTools_StoreAndSearch(t *testing.T) {
	ltm, err := memory.NewFileBasedMemory(filepath.Join(t.TempDir(), "agent-memory"), 100)
	require.NoError(t, err)

	stm := memory.NewShortTermMemory(memory.ShortTermConfig{}, nil)
	stm.Add(llm.Message{Role: "user", Content: "Задача: настроить память агента"})
	stm.Add(llm.Message{Role: "assistant", Content: "Создана система памяти с суммаризацией"})

	reg := agent.NewToolRegistry()
	ts := agenttools.NewMemoryTools(ltm, stm)
	require.Len(t, ts, 5) // store/search/list/delete + recall
	for _, tool := range ts {
		require.NoError(t, reg.Register(tool))
	}

	exec := func(name string, args map[string]any) *agent.ToolResult {
		t.Helper()
		tool, ok := reg.Get(name)
		require.True(t, ok, "инструмент %s зарегистрирован", name)
		tr, execErr := tool.Execute(context.Background(), args)
		require.NoError(t, execErr)
		require.NotNil(t, tr)
		return tr
	}

	// memory_store.
	tr := exec("memory_store", map[string]any{
		"key":     "stack",
		"content": "В проекте используется Go 1.21 и gin",
		"tags":    []any{"go", "backend"},
	})
	require.False(t, tr.IsError)
	require.Contains(t, tr.Output, "stack")

	// memory_search.
	tr = exec("memory_search", map[string]any{"query": "go backend"})
	require.False(t, tr.IsError)
	require.Contains(t, tr.Output, "Go 1.21")
	require.Contains(t, tr.Output, "stack")

	// memory_list.
	tr = exec("memory_list", nil)
	require.False(t, tr.IsError)
	require.Contains(t, tr.Output, "stack")

	// memory_recall — история текущей сессии.
	tr = exec("memory_recall", map[string]any{"last": 10})
	require.False(t, tr.IsError)
	require.Contains(t, tr.Output, "Задача: настроить память агента")
	require.Contains(t, tr.Output, "система памяти с суммаризацией")

	// memory_delete.
	tr = exec("memory_delete", map[string]any{"key": "stack"})
	require.False(t, tr.IsError)
	require.Contains(t, tr.Output, "stack")

	// Повторное удаление — негативный observation (не Go-ошибка).
	tr = exec("memory_delete", map[string]any{"key": "stack"})
	require.True(t, tr.IsError)
	require.Contains(t, tr.Output, "memory_list")

	// Пустая память.
	tr = exec("memory_list", nil)
	require.Contains(t, tr.Output, "пуста")
}

func TestMemoryTools_Validation(t *testing.T) {
	ltm, err := memory.NewFileBasedMemory(filepath.Join(t.TempDir(), "mem"), 10)
	require.NoError(t, err)

	// Обязательные аргументы — Go-ошибка инструмента.
	_, err = agenttools.NewMemoryStoreTool(ltm).Execute(context.Background(), map[string]any{"key": "k"})
	require.Error(t, err)
	_, err = agenttools.NewMemorySearchTool(ltm).Execute(context.Background(), nil)
	require.Error(t, err)
	_, err = agenttools.NewMemoryDeleteTool(ltm).Execute(context.Background(), map[string]any{})
	require.Error(t, err)

	// recall без краткосрочной памяти.
	tr, err := agenttools.NewMemoryRecallTool(nil).Execute(context.Background(), nil)
	require.NoError(t, err)
	require.Contains(t, tr.Output, "пуста")
}

func TestNewMemoryTools_NilDeps(t *testing.T) {
	require.Empty(t, agenttools.NewMemoryTools(nil, nil))

	stm := memory.NewShortTermMemory(memory.ShortTermConfig{}, nil)
	ts := agenttools.NewMemoryTools(nil, stm)
	require.Len(t, ts, 1)
	require.Equal(t, "memory_recall", ts[0].Name())
}
