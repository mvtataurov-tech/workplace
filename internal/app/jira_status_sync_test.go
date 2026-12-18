package app

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/testutil"
)

type fakePusher struct {
	mu    sync.Mutex
	calls []string
	err   error
}

func (f *fakePusher) PushStatus(_ context.Context, id, st string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, id+"="+st)
	return f.err
}

type fakeArtifacts map[string]*domain.Artifact

func (f fakeArtifacts) Load(id string) (*domain.Artifact, error) {
	if a, ok := f[id]; ok {
		return a, nil
	}
	return nil, fmt.Errorf("нет артефакта")
}

type syncFixture struct {
	svc    *TaskService
	store  *mockTaskStore
	push   *fakePusher
	sync   *StatusSync
	logs   []string
	logsMu sync.Mutex
}

func newSyncFixture(t *testing.T, arts artifactLoader) *syncFixture {
	t.Helper()
	svc, store, _ := newTaskFixture(t)
	f := &syncFixture{svc: svc, store: store, push: &fakePusher{}}
	f.sync = NewStatusSync(store, arts, f.push, func(m string) {
		f.logsMu.Lock()
		f.logs = append(f.logs, m)
		f.logsMu.Unlock()
	})
	svc.SetStatusHook(f.sync.OnStatusChanged)
	return f
}

func TestStatusSyncPushesWithStoredLink(t *testing.T) {
	f := newSyncFixture(t, nil)
	require.NoError(t, f.svc.CreateStory(&domain.Story{ID: "s", ParentID: "feature_auth", Title: "s", ExternalID: "WP-1"}))
	require.NoError(t, f.svc.SetStoryStatus("s", domain.TaskInProgress))
	f.sync.Wait()
	assert.Equal(t, []string{"WP-1=in_progress"}, f.push.calls)
}

func TestStatusSyncLazyLinkFromArtifact(t *testing.T) {
	arts := fakeArtifacts{"s": testutil.NewArtifact(testutil.WithID("s"), testutil.WithType(domain.ArtifactStory),
		testutil.WithMetadata(map[string]string{domain.MetaExternalID: "WP-9", domain.MetaExternalURL: "https://j/browse/WP-9", domain.MetaExternalSystem: domain.SystemJira}))}
	f := newSyncFixture(t, arts)
	require.NoError(t, f.svc.CreateStory(&domain.Story{ID: "s", ParentID: "feature_auth", Title: "s"}))
	require.NoError(t, f.svc.SetStoryStatus("s", domain.TaskDone))
	f.sync.Wait()
	assert.Equal(t, []string{"WP-9=done"}, f.push.calls)
	assert.Equal(t, "WP-9", f.store.stories["s"].ExternalID, "связь запомнена в истории")
	assert.Equal(t, domain.TaskDone, f.store.stories["s"].Status)
}

func TestStatusSyncNoLinkOnlyLogs(t *testing.T) {
	f := newSyncFixture(t, fakeArtifacts{})
	require.NoError(t, f.svc.CreateStory(&domain.Story{ID: "s", ParentID: "feature_auth", Title: "s"}))
	require.NoError(t, f.svc.SetStoryStatus("s", domain.TaskDone))
	f.sync.Wait()
	assert.Empty(t, f.push.calls)
	require.Len(t, f.logs, 1)
	assert.Contains(t, f.logs[0], "нет связи")
}

func TestStatusSyncJiraErrorDoesNotRollBack(t *testing.T) {
	f := newSyncFixture(t, nil)
	f.push.err = fmt.Errorf("jira недоступна")
	require.NoError(t, f.svc.CreateStory(&domain.Story{ID: "s", ParentID: "feature_auth", Title: "s", ExternalID: "WP-1"}))
	require.NoError(t, f.svc.SetStoryStatus("s", domain.TaskDone))
	f.sync.Wait()
	assert.Equal(t, domain.TaskDone, f.store.stories["s"].Status)
	require.Len(t, f.logs, 1)
	assert.Contains(t, f.logs[0], "jira недоступна")
}

func TestStatusSyncLastStatusWins(t *testing.T) {
	f := newSyncFixture(t, nil)
	require.NoError(t, f.svc.CreateStory(&domain.Story{ID: "s", ParentID: "feature_auth", Title: "s", ExternalID: "WP-1"}))
	require.NoError(t, f.svc.SetStoryStatus("s", domain.TaskInProgress))
	require.NoError(t, f.svc.SetStoryStatus("s", domain.TaskDone))
	f.sync.Wait()
	require.NotEmpty(t, f.push.calls)
	assert.Equal(t, "WP-1=done", f.push.calls[len(f.push.calls)-1])
}

func TestStatusSyncFromSyncStatuses(t *testing.T) {
	f := newSyncFixture(t, nil)
	require.NoError(t, f.svc.CreateStory(&domain.Story{ID: "s", ParentID: "feature_auth", Title: "s", ExternalID: "WP-1"}))
	g := f.svc.git.(*mockTaskGit)
	g.prStates["feature/s"] = "MERGED"
	_, err := f.svc.SyncStatuses()
	require.NoError(t, err)
	f.sync.Wait()
	assert.Equal(t, []string{"WP-1=done"}, f.push.calls)
}

func TestStatusSyncNilSafe(t *testing.T) {
	var s *StatusSync
	s.OnStatusChanged(&domain.Story{ID: "x"})
	NewStatusSync(nil, nil, nil, nil).OnStatusChanged(&domain.Story{ID: "x"})
}
