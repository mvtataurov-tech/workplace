// Тест отмены конкурентной синхронизации PR-статусов (fallback-путь
// queryPRStatesPerBranch): cancel() родительского контекста должен
// прервать все syncParallelism горутин (errgroup.WithContext + SetLimit)
// и вернуть управление из syncStatuses за ≤ 100 мс, не оставив висящих
// запросов к git.
package app

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// blockingPRGit — мок taskGit + ctxPullRequestStater: каждый запрос
// состояния PR блокируется до отмены контекста (или 5-секундной страховки).
// batchPRStater НЕ реализует — принудительный fallback-путь с конкурентными
// поштучными запросами.
type blockingPRGit struct {
	mu          sync.Mutex
	current     string
	inFlight    int
	maxInFlight int
	started     int
}

func (g *blockingPRGit) CreateBranch(name string) error    { g.current = name; return nil }
func (g *blockingPRGit) Checkout(b string) error           { g.current = b; return nil }
func (g *blockingPRGit) GetCurrentBranch() (string, error) { return g.current, nil }

// PullRequestState — legacy-вариант без контекста; не должен вызываться
// (реализатор PullRequestStateCtx есть), но нужен для интерфейса taskGit.
func (g *blockingPRGit) PullRequestState(branch string) (string, error) {
	return g.PullRequestStateCtx(context.Background(), branch)
}

func (g *blockingPRGit) PullRequestStateCtx(ctx context.Context, branch string) (string, error) {
	g.mu.Lock()
	g.inFlight++
	g.started++
	if g.inFlight > g.maxInFlight {
		g.maxInFlight = g.inFlight
	}
	g.mu.Unlock()

	select {
	case <-ctx.Done():
		g.mu.Lock()
		g.inFlight--
		g.mu.Unlock()
		return "", ctx.Err()
	case <-time.After(5 * time.Second):
		// Страховка от вечного блокирования: если запрос дожил до
		// таймаута — отмена контекста не сработала.
		g.mu.Lock()
		g.inFlight--
		g.mu.Unlock()
		return "", errors.New("запрос PR пережил отмену контекста")
	}
}

// TestTaskService_PRSync_ContextCancellation — cancel() родительского
// контекста прерывает все 8 горутин fallback-пути за ≤ 100 мс: висящих
// запросов к git не остаётся, не стартовавшие горутины коротко замыкаются
// на ctx.Err(), ошибки отменённых историй собираются в общий результат.
func TestTaskService_PRSync_ContextCancellation(t *testing.T) {
	const n = 24 // заведомо больше syncParallelism

	store := newMockTaskStore()
	gitm := &blockingPRGit{current: "main"}
	svc := NewTaskService(store, gitm)
	require.NoError(t, svc.CreateFeature(&domain.Feature{ID: "feature_x", Title: "X"}))
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("s_%02d", i)
		require.NoError(t, svc.CreateStory(&domain.Story{ID: id, ParentID: "feature_x", Title: id}))
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	type syncOutcome struct {
		changed []string
		err     error
	}
	done := make(chan syncOutcome, 1)
	go func() {
		changed, err := svc.syncStatuses(ctx)
		done <- syncOutcome{changed, err}
	}()

	// Все syncParallelism слотов заняты блокированными запросами.
	deadline := time.Now().Add(2 * time.Second)
	for {
		gitm.mu.Lock()
		inFlight := gitm.inFlight
		gitm.mu.Unlock()
		if inFlight >= syncParallelism {
			break
		}
		require.Less(t, time.Now(), deadline, "горутини не стартовали за 2 с")
		time.Sleep(time.Millisecond)
	}

	// Отмена родительского контекста → все горутины завершаются.
	start := time.Now()
	cancel()

	select {
	case res := <-done:
		assert.Less(t, time.Since(start), 100*time.Millisecond,
			"завершение syncStatuses после cancel() дольше 100 мс")
		assert.Empty(t, res.changed, "статусы не применялись — отмена сработала до фазы 2")
		assert.ErrorIs(t, res.err, context.Canceled, "ошибки историй — ошибка отмены")
	case <-time.After(100 * time.Millisecond):
		t.Fatal("syncStatuses не завершилась за 100 мс после cancel() — висящие горутины")
	}

	gitm.mu.Lock()
	defer gitm.mu.Unlock()
	assert.Zero(t, gitm.inFlight, "висящих запросов к git не осталось")
	assert.Equal(t, syncParallelism, gitm.started,
		"лимит SetLimit(8): остальные горутины коротко замкнулись на ctx.Err()")
	assert.Equal(t, syncParallelism, gitm.maxInFlight)
}
