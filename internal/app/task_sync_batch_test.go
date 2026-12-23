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
	gitMock := &benchSyncGit{batch: true}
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

// TestSyncStatusesBatchFallsBack — batch-запрос упал: SyncStatuses откатывается
// на конкурентные поштучные запросы и результат тот же.
func TestSyncStatusesBatchFallsBack(t *testing.T) {
	store := benchStories(3)
	svc := NewTaskService(store, &fallingBackGit{benchSyncGit: benchSyncGit{}})

	changed, err := svc.SyncStatuses()
	require.NoError(t, err)
	assert.Len(t, changed, 3)
}

// fallingBackGit — batchPRStater, который всегда падает (проверка отката).
type fallingBackGit struct {
	benchSyncGit
}

func (g *fallingBackGit) PullRequestStates([]string) (map[string]string, error) {
	return nil, assert.AnError
}
