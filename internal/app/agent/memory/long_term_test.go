package memory_test

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/app/agent/memory"
)

func newFileMemory(t *testing.T, maxEntries int) *memory.FileBasedMemory {
	t.Helper()
	m, err := memory.NewFileBasedMemory(filepath.Join(t.TempDir(), "agent-memory"), maxEntries)
	require.NoError(t, err)
	return m
}

// --- Store / Search (AGENT-MEM-02) ------------------------------------------------

func TestLongTermMemory_FileBased_StoreAndSearch(t *testing.T) {
	m := newFileMemory(t, 100)

	require.NoError(t, m.Store("stack/go", "В проекте используется Go 1.21 и фреймворк gin",
		map[string]any{"tags": []string{"go", "backend"}}))
	require.NoError(t, m.Store("db/tests", "Для тестов нужен PostgreSQL", nil))
	require.NoError(t, m.Store("ui/theme", "Тёмная тема интерфейса по умолчанию", nil))

	// Поиск: совпадение с ключом весит выше, чем только с контентом.
	res, err := m.Search("go backend", 5)
	require.NoError(t, err)
	require.NotEmpty(t, res)
	require.Equal(t, "stack/go", res[0].Key)
	require.Greater(t, res[0].Score, float64(0))

	// Поиск по контенту.
	res, err = m.Search("PostgreSQL", 5)
	require.NoError(t, err)
	require.Len(t, res, 1)
	require.Equal(t, "db/tests", res[0].Key)

	// Нет совпадений — пустой результат без ошибки.
	res, err = m.Search("kubernetes", 5)
	require.NoError(t, err)
	require.Empty(t, res)

	// Лимит результатов.
	all, err := m.List()
	require.NoError(t, err)
	require.Len(t, all, 3)

	res, err = m.Search("е", 2) // широкий запрос с лимитом
	require.NoError(t, err)
	require.LessOrEqual(t, len(res), 2)
}

func TestLongTermMemory_FileBased_ListRecencyOrder(t *testing.T) {
	m := newFileMemory(t, 100)
	require.NoError(t, m.Store("first", "первая запись", nil))
	time.Sleep(2 * time.Millisecond)
	require.NoError(t, m.Store("second", "вторая запись", nil))

	all, err := m.List()
	require.NoError(t, err)
	require.Len(t, all, 2)
	require.Equal(t, "second", all[0].Key) // недавние первыми
	require.False(t, all[0].CreatedAt.Before(all[1].CreatedAt))
}

func TestLongTermMemory_FileBased_OverwriteKeepsSingleEntry(t *testing.T) {
	m := newFileMemory(t, 100)
	require.NoError(t, m.Store("key", "старый контент", nil))
	require.NoError(t, m.Store("key", "новый контент", map[string]any{"tags": []string{"v2"}}))

	all, err := m.List()
	require.NoError(t, err)
	require.Len(t, all, 1)
	require.Equal(t, "новый контент", all[0].Content)
}

// --- Delete ------------------------------------------------------------------------

func TestLongTermMemory_FileBased_Delete(t *testing.T) {
	m := newFileMemory(t, 100)
	require.NoError(t, m.Store("keep", "останется", nil))
	require.NoError(t, m.Store("drop", "удалится", nil))

	require.NoError(t, m.Delete("drop"))

	all, err := m.List()
	require.NoError(t, err)
	require.Len(t, all, 1)
	require.Equal(t, "keep", all[0].Key)

	// Повторное удаление — ErrMemoryNotFound.
	err = m.Delete("drop")
	require.ErrorIs(t, err, memory.ErrMemoryNotFound)

	// Пустой ключ.
	err = m.Delete("  ")
	require.ErrorIs(t, err, memory.ErrEmptyKey)
}

func TestLongTermMemory_FileBased_StoreValidation(t *testing.T) {
	m := newFileMemory(t, 100)
	require.ErrorIs(t, m.Store("", "контент", nil), memory.ErrEmptyKey)
}

// --- Eviction по max_entries ---------------------------------------------------------

func TestLongTermMemory_FileBased_MaxEntriesEviction(t *testing.T) {
	m := newFileMemory(t, 2)

	require.NoError(t, m.Store("a", "самая старая", nil))
	time.Sleep(2 * time.Millisecond)
	require.NoError(t, m.Store("b", "вторая", nil))
	time.Sleep(2 * time.Millisecond)
	require.NoError(t, m.Store("c", "самая свежая", nil))

	all, err := m.List()
	require.NoError(t, err)
	require.Len(t, all, 2) // вытеснена самая старая запись «a»

	keys := map[string]bool{}
	for _, e := range all {
		keys[e.Key] = true
	}
	require.False(t, keys["a"])
	require.True(t, keys["b"])
	require.True(t, keys["c"])
}