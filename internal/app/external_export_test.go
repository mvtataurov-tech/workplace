package app

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/storage"
	"github.com/mvtataurov-tech/workplace/internal/testutil"
)

type fakeTools struct {
	created []domain.ExternalTask
	failOn  int // номер вызова (с 1), на котором возвращается ошибка
}

func (f *fakeTools) CreateTask(_ context.Context, t domain.ExternalTask) (*domain.ExternalTask, error) {
	f.created = append(f.created, t)
	if f.failOn == len(f.created) {
		return nil, errors.New("jira недоступна")
	}
	t.ID = "WP-" + string(rune('0'+len(f.created)))
	t.URL = "https://c.atlassian.net/browse/" + t.ID
	return &t, nil
}

type noopGit struct{ commits []string }

func (g *noopGit) Commit(message string, _ []string) error {
	g.commits = append(g.commits, message)
	return nil
}

func storyStore(t *testing.T) *storage.FileStore {
	t.Helper()
	s := storage.NewFileStore(t.TempDir())
	for _, id := range []string{"story_a", "story_b", "story_c"} {
		require.NoError(t, s.Save(testutil.NewArtifact(testutil.WithID(id), testutil.WithType(domain.ArtifactStory),
			testutil.WithTitle("Заголовок "+id), testutil.WithContent("Описание "+id), testutil.WithStatus(domain.Draft))))
	}
	return s
}

func approveStories(t *testing.T, store *storage.FileStore, tools taskCreator, logs *[]string) *noopGit {
	t.Helper()
	g := &noopGit{}
	m := NewStageManager(store, g)
	m.SetApprovalHook(NewStoryExporter(store, tools, func(s string) { *logs = append(*logs, s) }).OnApproved)
	// доводим менеджер до этапа Stories
	for _, st := range []domain.Stage{domain.StageEpic, domain.StageRequirements, domain.StageArchitecture, domain.StageFeatures, domain.StageStories} {
		require.NoError(t, m.Transition(st, domain.Approved))
	}
	return g
}

func TestApprovingStoriesCreatesJiraTasksAndStoresLinks(t *testing.T) {
	store := storyStore(t)
	tools := &fakeTools{}
	var logs []string
	approveStories(t, store, tools, &logs)

	require.Len(t, tools.created, 3)
	assert.Equal(t, "Заголовок story_a", tools.created[0].Title)
	assert.Equal(t, "Описание story_a", tools.created[0].Description)
	a, err := store.Load("story_a")
	require.NoError(t, err)
	assert.Equal(t, domain.Approved, a.Status)
	assert.Equal(t, "WP-1", a.Metadata[domain.MetaExternalID])
	assert.Equal(t, "https://c.atlassian.net/browse/WP-1", a.Metadata[domain.MetaExternalURL])
	assert.Equal(t, domain.SystemJira, a.Metadata[domain.MetaExternalSystem])
	assert.Empty(t, logs)

	// Повторный вызов не создаёт дубликаты.
	exp := NewStoryExporter(store, tools, nil)
	list, _ := store.ListByStage(domain.StageStories)
	exp.OnApproved(domain.StageStories, list)
	assert.Len(t, tools.created, 3)
}

func TestJiraFailureDoesNotBlockApprovalAndStopsExport(t *testing.T) {
	store := storyStore(t)
	tools := &fakeTools{failOn: 2}
	var logs []string
	g := approveStories(t, store, tools, &logs)

	assert.Equal(t, "Approve stories", g.commits[len(g.commits)-1], "этап утверждён несмотря на сбой Jira")
	assert.Len(t, tools.created, 2, "после первого сбоя остальные истории пропущены")
	require.Len(t, logs, 1)
	assert.Contains(t, logs[0], "не выполнен")
	b, _ := store.Load("story_b")
	assert.Empty(t, b.Metadata[domain.MetaExternalID])
	a, _ := store.Load("story_a")
	assert.Equal(t, "WP-1", a.Metadata[domain.MetaExternalID])
}

func TestExporterIgnoresOtherStagesAndNilTools(t *testing.T) {
	store := storyStore(t)
	tools := &fakeTools{}
	list, _ := store.ListByStage(domain.StageStories)
	NewStoryExporter(store, tools, nil).OnApproved(domain.StageRequirements, list)
	NewStoryExporter(store, nil, nil).OnApproved(domain.StageStories, list)
	assert.Empty(t, tools.created)
}
