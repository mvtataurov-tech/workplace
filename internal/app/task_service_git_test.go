package app_test

import (
	"os/exec"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	workapp "github.com/mvtataurov-tech/workplace/internal/app"
	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/git"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/storage"
)

// Сквозная проверка с реальным git: создание истории создаёт ветку
// feature/<id>, а рабочая ветка пользователя не меняется.
func TestTaskServiceRealGitBranch(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git не найден в PATH")
	}
	dir := t.TempDir()
	g := git.NewGitManager(dir)
	require.NoError(t, g.Init())
	require.NoError(t, exec.Command("git", "-C", dir, "checkout", "-q", "-b", "main").Run())
	require.NoError(t, exec.Command("git", "-C", dir, "commit", "-q", "--allow-empty", "-m", "init").Run())

	svc := workapp.NewTaskService(storage.NewTaskStore(dir+"/.workplace"), g)
	require.NoError(t, svc.CreateFeature(&domain.Feature{ID: "feature_auth", Title: "Auth"}))
	require.NoError(t, svc.CreateStory(&domain.Story{ID: "story_001", ParentID: "feature_auth", Title: "Login form"}))

	out, err := exec.Command("git", "-C", dir, "branch", "--list", "feature/story_001").Output()
	require.NoError(t, err)
	assert.Contains(t, string(out), "feature/story_001")

	cur, err := g.GetCurrentBranch()
	require.NoError(t, err)
	assert.Equal(t, "main", cur)
}
