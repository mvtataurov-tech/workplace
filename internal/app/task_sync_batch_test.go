package app

import (
	"testing"

	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSyncStatusesUsesBatchPath — git с batchPRStater: состояния берутся
// одним вызовом, статусы применяются те же правила, что и в fallback-пути.
func TestSyncStatusesUsesBatchPath(t *testing.T) {
	store := benchStories(3)
	gitMock := &benchBatchGit{}
	svc := NewTaskService(store, gitMock)

	changed, err := svc.SyncStatuses()
	require.NoError(t, err)
	assert.Equal(t, []string{"story_0000", "story_0001", "story_0002"}, changed)
	// Один внешний вызов на все три ветки (вместо трёх поштучных).
	assert.EqualValues(t, 1, gitMock.prCalls.Load())
	for _, st := range store.stories {
		assert.Equal(t, domain.TaskInProgress, st.Status) // OPEN: draft → in_progress
	}
}

// TestSyncStatusesBatchFallsBack — batch-запрос падает: SyncStatuses
// откатывается на конкурентные поштучные запросы, результат тот же.
func TestSyncStatusesBatchFallsBack(t *testing.T) {
	store := benchStories(3)
	svc := NewTaskService(store, &fallingBackGit{})

	changed, err := svc.SyncStatuses()
	require.NoError(t, err)
	assert.Len(t, changed, 3)
}

// TestSyncStatusesAsync — асинхронная синхронизация отдаёт результат в канал.
func TestSyncStatusesAsync(t *testing.T) {
	store := benchStories(2)
	svc := NewTaskService(store, &benchBatchGit{})

	res := <-svc.SyncStatusesAsync()
	require.NoError(t, res.Err)
	assert.Len(t, res.Changed, 2)
}

// fallingBackGit — batchPRStater, который всегда падает (проверка отката).
type fallingBackGit struct {
	benchBatchGit
}

func (g *fallingBackGit) PullRequestStates([]string) (map[string]string, error) {
	return nil, assert.AnError
}
