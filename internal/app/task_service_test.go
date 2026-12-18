package app

import (
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// mockTaskStore — in-memory хранилище задач.
type mockTaskStore struct {
	mu       sync.Mutex
	features map[string]*domain.Feature
	stories  map[string]*domain.Story
}

func newMockTaskStore() *mockTaskStore {
	return &mockTaskStore{features: map[string]*domain.Feature{}, stories: map[string]*domain.Story{}}
}

func (m *mockTaskStore) SaveFeature(f *domain.Feature) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := *f
	m.features[f.ID] = &c
	return nil
}
func (m *mockTaskStore) SaveStory(s *domain.Story) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := *s
	m.stories[s.ID] = &c
	return nil
}
func (m *mockTaskStore) LoadFeature(id string) (*domain.Feature, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if f, ok := m.features[id]; ok {
		c := *f
		return &c, nil
	}
	return nil, errors.New("not found: " + id)
}
func (m *mockTaskStore) LoadStory(id string) (*domain.Story, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.stories[id]; ok {
		c := *s
		return &c, nil
	}
	return nil, errors.New("not found: " + id)
}
func (m *mockTaskStore) ListFeatures() ([]*domain.Feature, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*domain.Feature
	for _, f := range m.features {
		c := *f
		out = append(out, &c)
	}
	return out, nil
}
func (m *mockTaskStore) ListStories() ([]*domain.Story, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*domain.Story
	for _, s := range m.stories {
		c := *s
		out = append(out, &c)
	}
	return out, nil
}

// mockTaskGit — мок git: журнал вызовов и состояния PR по веткам.
type mockTaskGit struct {
	current  string
	calls    []string
	prStates map[string]string
	failPR   map[string]bool
	failBr   bool
}

func (m *mockTaskGit) CreateBranch(name string) error {
	if m.failBr {
		return errors.New("boom")
	}
	m.calls = append(m.calls, "create:"+name)
	m.current = name
	return nil
}
func (m *mockTaskGit) Checkout(b string) error {
	m.calls = append(m.calls, "checkout:"+b)
	m.current = b
	return nil
}
func (m *mockTaskGit) GetCurrentBranch() (string, error) { return m.current, nil }
func (m *mockTaskGit) PullRequestState(b string) (string, error) {
	if m.failPR[b] {
		return "", fmt.Errorf("gh failed")
	}
	return m.prStates[b], nil
}

func newTaskFixture(t *testing.T) (*TaskService, *mockTaskStore, *mockTaskGit) {
	t.Helper()
	store := newMockTaskStore()
	g := &mockTaskGit{current: "main", prStates: map[string]string{}, failPR: map[string]bool{}}
	svc := NewTaskService(store, g)
	require.NoError(t, svc.CreateFeature(&domain.Feature{ID: "feature_auth", Title: "Авторизация"}))
	return svc, store, g
}

func TestTaskServiceCreateFeatureDefaults(t *testing.T) {
	svc, store, _ := newTaskFixture(t)

	f := store.features["feature_auth"]
	assert.Equal(t, DefaultEpicID, f.ParentID)
	assert.Equal(t, domain.TaskDraft, f.Status)

	// Дубликат и пустой заголовок — ошибки.
	assert.Error(t, svc.CreateFeature(&domain.Feature{ID: "feature_auth", Title: "x"}))
	assert.Error(t, svc.CreateFeature(&domain.Feature{ID: "f2"}))
}

func TestTaskServiceCreateStory(t *testing.T) {
	svc, store, g := newTaskFixture(t)

	err := svc.CreateStory(&domain.Story{ID: "story_001", ParentID: "feature_auth", Title: "Login form"})
	require.NoError(t, err)

	// Создана feature-ветка, пользователь возвращён на исходную.
	assert.Equal(t, []string{"create:feature/story_001", "checkout:main"}, g.calls)
	assert.Equal(t, "main", g.current)

	saved := store.stories["story_001"]
	require.NotNil(t, saved)
	assert.Equal(t, "feature/story_001", saved.Branch)
	assert.Equal(t, domain.TaskDraft, saved.Status)
}

func TestTaskServiceCreateStoryErrors(t *testing.T) {
	svc, store, g := newTaskFixture(t)

	// Неизвестная фича — без ветки и файла.
	err := svc.CreateStory(&domain.Story{ID: "s1", ParentID: "nope", Title: "x"})
	require.Error(t, err)
	assert.Empty(t, g.calls)
	assert.Empty(t, store.stories)

	// Ошибка git — история не сохраняется.
	g.failBr = true
	err = svc.CreateStory(&domain.Story{ID: "s2", ParentID: "feature_auth", Title: "x"})
	require.Error(t, err)
	assert.Empty(t, store.stories)

	// Дубликат.
	g.failBr = false
	require.NoError(t, svc.CreateStory(&domain.Story{ID: "s3", ParentID: "feature_auth", Title: "x"}))
	assert.Error(t, svc.CreateStory(&domain.Story{ID: "s3", ParentID: "feature_auth", Title: "x"}))
}

func TestTaskServiceSyncStatuses(t *testing.T) {
	svc, store, g := newTaskFixture(t)
	for _, id := range []string{"s_merged", "s_open", "s_none", "s_closed", "s_err"} {
		require.NoError(t, svc.CreateStory(&domain.Story{ID: id, ParentID: "feature_auth", Title: id}))
	}
	g.prStates["feature/s_merged"] = "MERGED"
	g.prStates["feature/s_open"] = "OPEN"
	g.prStates["feature/s_closed"] = "CLOSED"
	g.failPR["feature/s_err"] = true

	changed, err := svc.SyncStatuses()
	assert.Error(t, err, "ошибка одной истории возвращается, но не прерывает проход")
	assert.ElementsMatch(t, []string{"s_merged", "s_open"}, changed)

	assert.Equal(t, domain.TaskDone, store.stories["s_merged"].Status)
	assert.Equal(t, domain.TaskInProgress, store.stories["s_open"].Status)
	assert.Equal(t, domain.TaskDraft, store.stories["s_none"].Status)
	assert.Equal(t, domain.TaskDraft, store.stories["s_closed"].Status)

	// Повторная синхронизация: OPEN → MERGED доводит историю до done.
	g.prStates["feature/s_open"] = "MERGED"
	changed, _ = svc.SyncStatuses()
	assert.Equal(t, []string{"s_open"}, changed)
	assert.Equal(t, domain.TaskDone, store.stories["s_open"].Status)
}

func TestTaskServiceSyncDoesNotRegress(t *testing.T) {
	svc, store, g := newTaskFixture(t)
	require.NoError(t, svc.CreateStory(&domain.Story{ID: "s", ParentID: "feature_auth", Title: "s"}))
	require.NoError(t, svc.SetStoryStatus("s", domain.TaskInProgress))
	g.prStates["feature/s"] = "OPEN"

	changed, err := svc.SyncStatuses()
	require.NoError(t, err)
	assert.Empty(t, changed)
	assert.Equal(t, domain.TaskInProgress, store.stories["s"].Status)
}

func TestTaskServiceSetStoryStatus(t *testing.T) {
	svc, store, _ := newTaskFixture(t)
	require.NoError(t, svc.CreateStory(&domain.Story{ID: "s", ParentID: "feature_auth", Title: "s"}))

	require.NoError(t, svc.SetStoryStatus("s", domain.TaskDone))
	assert.Equal(t, domain.TaskDone, store.stories["s"].Status)
	assert.Error(t, svc.SetStoryStatus("s", "wat"))
	assert.Error(t, svc.SetStoryStatus("missing", domain.TaskDone))
}

func TestTaskServiceTree(t *testing.T) {
	svc, _, _ := newTaskFixture(t)
	svc.SetEpic("epic_x", "Мой эпик")
	require.NoError(t, svc.CreateFeature(&domain.Feature{ID: "feature_b", Title: "B"}))
	require.NoError(t, svc.CreateStory(&domain.Story{ID: "s1", ParentID: "feature_auth", Title: "1"}))
	require.NoError(t, svc.CreateStory(&domain.Story{ID: "s2", ParentID: "feature_auth", Title: "2"}))

	tree, err := svc.Tree()
	require.NoError(t, err)
	assert.Equal(t, "epic_x", tree.EpicID)
	require.Len(t, tree.Features, 2)
	assert.Equal(t, "feature_auth", tree.Features[0].ID)
	assert.Len(t, tree.Features[0].Stories, 2)
	assert.Empty(t, tree.Features[1].Stories)
}

func TestTaskServiceWithoutGit(t *testing.T) {
	store := newMockTaskStore()
	svc := NewTaskService(store, nil)
	require.NoError(t, svc.CreateFeature(&domain.Feature{ID: "f", Title: "f"}))
	require.NoError(t, svc.CreateStory(&domain.Story{ID: "s", ParentID: "f", Title: "s"}))
	assert.Empty(t, store.stories["s"].Branch)
	_, err := svc.SyncStatuses()
	assert.Error(t, err)
}
