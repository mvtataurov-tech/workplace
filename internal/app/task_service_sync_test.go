// Тесты конкурентной синхронизации статусов TaskService.SyncStatuses:
// запросы состояний PR выполняются параллельно (errgroup, лимит
// syncParallelism), результаты применяются детерминированно в порядке
// историй — как при последовательной реализации.
package app

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// trackingTaskGit — мок taskGit, отслеживающий одновременные вызовы
// PullRequestState: каждый запрос «удерживает слот» задержкой, поэтому
// пересечение горутин видно через maxInFlight.
type trackingTaskGit struct {
	mu          sync.Mutex
	current     string
	inFlight    int
	maxInFlight int
	queries     int
	prStates    map[string]string
	failPR      map[string]bool
}

func (g *trackingTaskGit) CreateBranch(name string) error    { g.current = name; return nil }
func (g *trackingTaskGit) Checkout(b string) error           { g.current = b; return nil }
func (g *trackingTaskGit) GetCurrentBranch() (string, error) { return g.current, nil }

func (g *trackingTaskGit) PullRequestState(branch string) (string, error) {
	g.mu.Lock()
	g.inFlight++
	if g.inFlight > g.maxInFlight {
		g.maxInFlight = g.inFlight
	}
	g.queries++
	g.mu.Unlock()

	time.Sleep(20 * time.Millisecond) // окно пересечения с другими горутинами

	g.mu.Lock()
	g.inFlight--
	g.mu.Unlock()

	if g.failPR[branch] {
		return "", errors.New("gh failed")
	}
	return g.prStates[branch], nil
}

// TestTaskServiceSyncStatusesParallel — 24 истории (больше лимита): все
// состояния PR запрошены, результаты применены верно, запросы реально
// выполнялись параллельно, но не более syncParallelism одновременно.
func TestTaskServiceSyncStatusesParallel(t *testing.T) {
	const n = 24 // заведомо больше syncParallelism — лимит точно сработает

	store := newMockTaskStore()
	g := &trackingTaskGit{current: "main", prStates: map[string]string{}, failPR: map[string]bool{}}
	svc := NewTaskService(store, g)
	require.NoError(t, svc.CreateFeature(&domain.Feature{ID: "feature_x", Title: "X"}))

	for i := 0; i < n; i++ {
		id := fmt.Sprintf("s_%02d", i)
		require.NoError(t, svc.CreateStory(&domain.Story{ID: id, ParentID: "feature_x", Title: id}))
	}

	// Половина историй — MERGED, четверть — OPEN, одна — ошибка запроса.
	for i := 0; i < n/2; i++ {
		g.prStates[fmt.Sprintf("feature/s_%02d", i)] = "MERGED"
	}
	for i := n / 2; i < n-n/4; i++ {
		g.prStates[fmt.Sprintf("feature/s_%02d", i)] = "OPEN"
	}
	g.failPR[fmt.Sprintf("feature/s_%02d", n-1)] = true

	changed, err := svc.SyncStatuses()

	// Результаты те же, что при последовательном проходе:
	// MERGED → done; OPEN (из draft) → in_progress.
	require.Error(t, err, "ошибка одной истории не прерывает проход")
	assert.Len(t, changed, n/2+n/4)
	for i := 0; i < n/2; i++ {
		assert.Equal(t, domain.TaskDone, store.stories[fmt.Sprintf("s_%02d", i)].Status, "MERGED → done")
	}
	for i := n / 2; i < n-n/4; i++ {
		assert.Equal(t, domain.TaskInProgress, store.stories[fmt.Sprintf("s_%02d", i)].Status, "OPEN → in_progress")
	}

	// Запросы действительно шли параллельно, но в пределах лимита.
	assert.Greater(t, g.maxInFlight, 1, "вызовы PullRequestState должны пересекаться")
	assert.LessOrEqual(t, g.maxInFlight, syncParallelism, "параллелизм ограничен syncParallelism")
	assert.Equal(t, n, g.queries)
}

// TestTaskServiceSyncStatusesSkipsIrrelevant — истории без ветки и уже
// done-истории не порождают запросов к git вовсе.
func TestTaskServiceSyncStatusesSkipsIrrelevant(t *testing.T) {
	store := newMockTaskStore()
	g := &trackingTaskGit{current: "main", prStates: map[string]string{"feature/s_done": "MERGED"}, failPR: map[string]bool{}}

	// История без ветки — создана, когда git не был настроен.
	svcNoGit := NewTaskService(store, nil)
	require.NoError(t, svcNoGit.CreateFeature(&domain.Feature{ID: "f", Title: "F"}))
	require.NoError(t, svcNoGit.CreateStory(&domain.Story{ID: "s_nobranch", ParentID: "f", Title: "x"}))

	// Done-история с веткой — уже синхронизирована.
	svc := NewTaskService(store, g)
	require.NoError(t, svc.CreateStory(&domain.Story{ID: "s_done", ParentID: "f", Title: "y"}))
	require.NoError(t, svc.SetStoryStatus("s_done", domain.TaskDone))

	changed, err := svc.SyncStatuses()
	require.NoError(t, err)
	assert.Empty(t, changed)
	assert.Zero(t, g.queries, "нет кандидатов — ни одного запроса к git")
}
