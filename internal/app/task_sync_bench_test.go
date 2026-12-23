package app

import (
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// --- Фикстуры бенчмарка синхронизации статусов -----------------------------------

// benchTaskStore — in-memory реализация taskStorer.
type benchTaskStore struct {
	features []*domain.Feature
	stories  []*domain.Story
}

func (s *benchTaskStore) SaveFeature(f *domain.Feature) error { return nil }

func (s *benchTaskStore) SaveStory(st *domain.Story) error {
	for i, cur := range s.stories {
		if cur.ID == st.ID {
			s.stories[i] = st
			return nil
		}
	}
	s.stories = append(s.stories, st)
	return nil
}

func (s *benchTaskStore) LoadFeature(id string) (*domain.Feature, error) {
	for _, f := range s.features {
		if f.ID == id {
			cp := *f
			return &cp, nil
		}
	}
	return nil, fmt.Errorf("not found: %s", id)
}

func (s *benchTaskStore) LoadStory(id string) (*domain.Story, error) {
	for _, st := range s.stories {
		if st.ID == id {
			cp := *st
			return &cp, nil
		}
	}
	return nil, fmt.Errorf("not found: %s", id)
}

func (s *benchTaskStore) ListFeatures() ([]*domain.Feature, error) { return s.features, nil }

func (s *benchTaskStore) ListStories() ([]*domain.Story, error) {
	out := make([]*domain.Story, len(s.stories))
	for i, st := range s.stories {
		cp := *st
		out[i] = &cp
	}
	return out, nil
}

// benchSyncGit — фейковый git без batch-метода: PullRequestState имитирует
// внешний процесс gh pr view (счётчик вызовов — сколько раз «запустился gh»).
type benchSyncGit struct {
	prCalls atomic.Int64
	branch  string
}

func (g *benchSyncGit) CreateBranch(string) error { return nil }
func (g *benchSyncGit) Checkout(string) error     { return nil }
func (g *benchSyncGit) GetCurrentBranch() (string, error) {
	if g.branch == "" {
		return "main", nil
	}
	return g.branch, nil
}

func (g *benchSyncGit) PullRequestState(string) (string, error) {
	g.prCalls.Add(1)
	return "OPEN", nil
}

// benchBatchGit — тот же фейковый git + batchPRStater: состояния PR для всех
// веток одним вызовом (gh pr list).
type benchBatchGit struct {
	benchSyncGit
}

func (g *benchBatchGit) PullRequestStates(branches []string) (map[string]string, error) {
	g.prCalls.Add(1) // один внешний процесс на все ветки
	out := make(map[string]string, len(branches))
	for _, b := range branches {
		out[b] = "OPEN"
	}
	return out, nil
}

func benchStories(n int) *benchTaskStore {
	store := &benchTaskStore{}
	for i := 0; i < n; i++ {
		store.stories = append(store.stories, &domain.Story{
			ID:       fmt.Sprintf("story_%04d", i),
			ParentID: "feature_001",
			Title:    fmt.Sprintf("История %d", i),
			Status:   domain.TaskDraft,
			Branch:   fmt.Sprintf("feature/story_%04d", i),
		})
	}
	return store
}

// BenchmarkTaskSync_50_PerBranch — fallback-путь: 50 конкурентных
// gh pr view (лимит syncParallelism = 8).
func BenchmarkTaskSync_50_PerBranch(b *testing.B) {
	store := benchStories(50)
	gitMock := &benchSyncGit{}
	svc := NewTaskService(store, gitMock)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := svc.SyncStatuses(); err != nil {
			b.Fatal(err)
		}
	}
	b.Logf("внешних вызовов gh: %d", gitMock.prCalls.Load())
}

// BenchmarkTaskSync_50_Batch — batch-путь: один gh pr list на все ветки.
func BenchmarkTaskSync_50_Batch(b *testing.B) {
	store := benchStories(50)
	gitMock := &benchBatchGit{}
	svc := NewTaskService(store, gitMock)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := svc.SyncStatuses(); err != nil {
			b.Fatal(err)
		}
	}
	b.Logf("внешних вызовов gh: %d", gitMock.prCalls.Load())
}

// BenchmarkTaskSyncAsync — стоимость фоновой синхронизации (не блокирует UI):
// запуск горутины + доставка результата в канал.
func BenchmarkTaskSyncAsync(b *testing.B) {
	store := benchStories(50)
	gitMock := &benchBatchGit{}
	svc := NewTaskService(store, gitMock)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res := <-svc.SyncStatusesAsync()
		_ = res.Err
	}
}
