package storage

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

func TestTaskStoreRoundTrip(t *testing.T) {
	dir := t.TempDir()
	s := NewTaskStore(dir)

	require.NoError(t, s.SaveFeature(&domain.Feature{
		ID: "feature_auth", ParentID: "epic_001", Title: "Авторизация",
		Priority: domain.PriorityHigh, Content: "# Описание\n",
	}))
	require.NoError(t, s.SaveStory(&domain.Story{
		ID: "story_login", ParentID: "feature_auth", Title: "Форма: вход",
		Status: domain.TaskInProgress, Branch: "feature/story_login", PRNumber: 7,
	}))

	// Файлы лежат в features/ и stories/ с нужным front-matter.
	raw, err := os.ReadFile(filepath.Join(dir, "stories", "story_login.md"))
	require.NoError(t, err)
	for _, want := range []string{"parent_id: feature_auth", "status: in_progress", "priority: medium", "branch: feature/story_login", "pr: 7"} {
		assert.Contains(t, string(raw), want)
	}

	f, err := s.LoadFeature("feature_auth")
	require.NoError(t, err)
	assert.Equal(t, "epic_001", f.ParentID)
	assert.Equal(t, domain.TaskDraft, f.Status)
	assert.Equal(t, domain.PriorityHigh, f.Priority)
	assert.Equal(t, "# Описание\n", f.Content)

	st, err := s.LoadStory("story_login")
	require.NoError(t, err)
	assert.Equal(t, "Форма: вход", st.Title, "двоеточие в заголовке сохраняется")
	assert.Equal(t, domain.TaskInProgress, st.Status)
	assert.Equal(t, 7, st.PRNumber)
	assert.Equal(t, "feature/story_login", st.Branch)
}

func TestTaskStoreList(t *testing.T) {
	s := NewTaskStore(t.TempDir())

	fs, err := s.ListFeatures()
	require.NoError(t, err)
	assert.Empty(t, fs, "пустое хранилище")

	require.NoError(t, s.SaveFeature(&domain.Feature{ID: "b", Title: "B"}))
	require.NoError(t, s.SaveFeature(&domain.Feature{ID: "a", Title: "A"}))
	require.NoError(t, s.SaveStory(&domain.Story{ID: "s", ParentID: "a", Title: "S"}))

	fs, _ = s.ListFeatures()
	require.Len(t, fs, 2)
	assert.Equal(t, "a", fs[0].ID)
	ss, _ := s.ListStories()
	assert.Len(t, ss, 1)
}

func TestTaskStoreErrors(t *testing.T) {
	s := NewTaskStore(t.TempDir())

	_, err := s.LoadStory("nope")
	assert.True(t, errors.Is(err, ErrNotFound))
	_, err = s.LoadFeature("nope")
	assert.True(t, errors.Is(err, ErrNotFound))

	assert.Error(t, s.SaveStory(&domain.Story{ID: "s", Title: "no parent"}))

	// Защита от path traversal.
	require.NoError(t, s.SaveFeature(&domain.Feature{ID: "../evil", Title: "x"}))
	_, err = os.Stat(filepath.Join(s.Dir(), "features", "___evil.md"))
	assert.NoError(t, err)
}

// ArtifactStore не должен видеть файлы задач в подпапках.
func TestTaskStoreDoesNotAffectArtifactStore(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, NewTaskStore(dir).SaveFeature(&domain.Feature{ID: "f", Title: "F"}))

	list, err := NewFileStore(dir).ListByStage(domain.StageFeatures)
	require.NoError(t, err)
	assert.Empty(t, list)
}

func TestTaskStoreExternalLink(t *testing.T) {
	s := NewTaskStore(t.TempDir())
	require.NoError(t, s.SaveStory(&domain.Story{ID: "s", ParentID: "a", Title: "S",
		ExternalID: "WP-5", ExternalURL: "https://x.atlassian.net/browse/WP-5"}))
	st, err := s.LoadStory("s")
	require.NoError(t, err)
	assert.Equal(t, "WP-5", st.ExternalID)
	assert.Equal(t, "https://x.atlassian.net/browse/WP-5", st.ExternalURL)
}
