//go:build integration

package integration

import (
	"errors"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/app"
	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/git"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/storage"
)

// newTasks — TaskService с настоящими TaskStore и git.
func newTasks(t *testing.T, p *project) (*app.TaskService, *storage.TaskStore) {
	t.Helper()
	ts := storage.NewTaskStore(p.Dir + "/" + storage.DefaultDir)
	svc := app.NewTaskService(ts, p.Git)
	require.NoError(t, svc.CreateFeature(&domain.Feature{ID: "feature_auth", Title: "Авторизация"}))
	return svc, ts
}

func TestCreateStoryCreatesBranchAndKeepsCurrent(t *testing.T) {
	p := newProject(t)
	svc, ts := newTasks(t, p)
	main, err := p.Git.GetCurrentBranch()
	require.NoError(t, err)

	require.NoError(t, svc.CreateStory(&domain.Story{ID: "story_login", ParentID: "feature_auth", Title: "Вход"}))
	require.NoError(t, svc.CreateStory(&domain.Story{ID: "story_logout", ParentID: "feature_auth", Title: "Выход"}))

	assert.ElementsMatch(t, []string{main, "feature/story_login", "feature/story_logout"}, branches(t, p.Dir))
	cur, err := p.Git.GetCurrentBranch()
	require.NoError(t, err)
	assert.Equal(t, main, cur, "рабочее дерево осталось на исходной ветке")

	st, err := ts.LoadStory("story_login")
	require.NoError(t, err)
	assert.Equal(t, "feature/story_login", st.Branch)
	assert.Equal(t, domain.TaskDraft, st.Status)

	tree, err := svc.Tree()
	require.NoError(t, err)
	require.Len(t, tree.Features, 1)
	assert.Len(t, tree.Features[0].Stories, 2)
}

func TestCreateStoryBranchCollisionLeavesNoStory(t *testing.T) {
	p := newProject(t)
	svc, ts := newTasks(t, p)
	main, _ := p.Git.GetCurrentBranch()
	gitOut(t, p.Dir, "branch", "feature/story_login")

	err := svc.CreateStory(&domain.Story{ID: "story_login", ParentID: "feature_auth", Title: "Вход"})
	require.Error(t, err)
	_, loadErr := ts.LoadStory("story_login")
	assert.Error(t, loadErr, "история не сохранена")
	cur, _ := p.Git.GetCurrentBranch()
	assert.Equal(t, main, cur)
}

func TestCreateStoryRequiresParentFeature(t *testing.T) {
	p := newProject(t)
	svc, _ := newTasks(t, p)
	err := svc.CreateStory(&domain.Story{ID: "story_x", ParentID: "feature_missing", Title: "X"})
	require.Error(t, err)
	assert.Len(t, branches(t, p.Dir), 1, "ветка не создана")
}

func TestSyncStatusesWithPullRequests(t *testing.T) {
	setPR := installFakeGH(t)
	p := newProject(t)
	svc, _ := newTasks(t, p)
	for _, id := range []string{"story_open", "story_merged", "story_closed", "story_nopr"} {
		require.NoError(t, svc.CreateStory(&domain.Story{ID: id, ParentID: "feature_auth", Title: id}))
	}
	setPR("feature/story_open", "OPEN")
	setPR("feature/story_merged", "MERGED")
	setPR("feature/story_closed", "CLOSED")
	// у story_nopr PR нет: fake gh отвечает «no pull requests found»

	changed, err := svc.SyncStatuses()
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"story_open", "story_merged"}, changed)

	want := map[string]domain.TaskStatus{
		"story_open": domain.TaskInProgress, "story_merged": domain.TaskDone,
		"story_closed": domain.TaskDraft, "story_nopr": domain.TaskDraft,
	}
	// Статусы сохранены на диске: читаем новым хранилищем.
	fresh := storage.NewTaskStore(p.Dir + "/" + storage.DefaultDir)
	for id, status := range want {
		st, err := fresh.LoadStory(id)
		require.NoError(t, err)
		assert.Equal(t, status, st.Status, id)
	}

	tree, err := svc.Tree()
	require.NoError(t, err)
	assert.Equal(t, domain.TaskInProgress, tree.Features[0].EffectiveStatus())

	// Повторная синхронизация ничего не меняет; слияние второго PR завершает историю.
	changed, err = svc.SyncStatuses()
	require.NoError(t, err)
	assert.Empty(t, changed)
	setPR("feature/story_open", "MERGED")
	changed, err = svc.SyncStatuses()
	require.NoError(t, err)
	assert.Equal(t, []string{"story_open"}, changed)
}

func TestSyncStatusesWithoutGH(t *testing.T) {
	p := newProject(t)
	svc, _ := newTasks(t, p)
	require.NoError(t, svc.CreateStory(&domain.Story{ID: "story_a", ParentID: "feature_auth", Title: "A"}))

	// PATH без gh (git берётся из абсолютного пути менеджера не будет — оставляем только пустой каталог).
	t.Setenv("PATH", t.TempDir())
	_, err := svc.SyncStatuses()
	require.Error(t, err)
	assert.True(t, errors.Is(err, git.ErrGHNotFound), "ожидался ErrGHNotFound: %v", err)
}

func TestSetStoryStatusPersists(t *testing.T) {
	p := newProject(t)
	svc, _ := newTasks(t, p)
	require.NoError(t, svc.CreateStory(&domain.Story{ID: "story_a", ParentID: "feature_auth", Title: "A"}))
	require.NoError(t, svc.SetStoryStatus("story_a", domain.TaskDone))

	data, err := os.ReadFile(p.Dir + "/.workplace/stories/story_a.md")
	require.NoError(t, err)
	assert.Contains(t, string(data), "done")
	assert.Error(t, svc.SetStoryStatus("story_a", "bogus"))
	assert.Error(t, svc.SetStoryStatus("story_missing", domain.TaskDone))
}
