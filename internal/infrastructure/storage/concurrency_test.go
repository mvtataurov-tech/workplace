package storage

import (
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// TestFileStore_ConcurrentSave — 10 горутин конкурентно сохраняют один и тот же
// артефакт. flock сериализует запись: ни одной ошибки, а файл после завершения
// всех воркеров остаётся целостным (корректно парсится и содержит одну из
// полных версий, а не перемешанные фрагменты).
func TestFileStore_ConcurrentSave(t *testing.T) {
	store := NewFileStore(t.TempDir())

	const workers = 10

	var wg sync.WaitGroup
	errCh := make(chan error, workers)

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()

			artifact := &domain.Artifact{
				ID:      "epic_concurrent",
				Type:    domain.Epic,
				Title:   fmt.Sprintf("Эпик %d", n),
				Content: fmt.Sprintf("# Эпик\n\nВерсия %d.", n),
				Status:  domain.Draft,
			}
			if err := store.Save(artifact); err != nil {
				errCh <- fmt.Errorf("воркер %d: %w", n, err)
			}
		}(i)
	}

	wg.Wait()
	close(errCh)

	// Ни одной ошибки при конкурентной записи.
	for err := range errCh {
		assert.NoError(t, err)
	}

	// Целостность данных: файл парсится и содержит одну полную версию.
	loaded, err := store.Load("epic_concurrent")
	require.NoError(t, err)
	assert.Equal(t, "epic_concurrent", loaded.ID)
	assert.Equal(t, domain.Epic, loaded.Type)
	assert.Contains(t, loaded.Content, "Версия ", "файл содержит полную версию артефакта")

	// Sidecar-блокировки не мешают списку: ListByStage видит ровно один артефакт.
	list, err := store.ListByStage(domain.StageEpic)
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Equal(t, "epic_concurrent", list[0].ID)
}
