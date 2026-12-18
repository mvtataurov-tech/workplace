//go:build integration

package integration

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/app"
	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/shell"
	"github.com/mvtataurov-tech/workplace/internal/testutil"
)

func TestShellRunsInProjectDirectory(t *testing.T) {
	p := newProject(t)
	res, err := newShell().Run(context.Background(), "git log --format=%s", p.Dir)
	require.NoError(t, err)
	assert.Equal(t, "chore: init", strings.TrimSpace(res.Stdout))
	assert.Zero(t, res.ExitCode)
}

func TestShellBuildFailureOnBrokenGeneratedCode(t *testing.T) {
	requireTool(t, "go")
	p := newProject(t)
	srv := newLLMServer(t, always(reply{Content: "```\n// filename: go.mod\nmodule example.com/bad\n\ngo 1.21\n```\n" +
		"```go\n// filename: bad.go\npackage bad\n\nfunc Broken() int { return \"не число\" }\n```"}))
	require.NoError(t, p.Store.Save(testutil.NewArtifact(testutil.WithID("story_bad"),
		testutil.WithType(domain.ArtifactStory), testutil.WithTitle("Плохой код"))))

	gen := app.NewCodeGenerator(newClient(t, srv, nil), p.Store, p.Git, app.ProjectConfig{SkipValidation: true})
	gen.SetOutputDir(p.Dir)
	require.NoError(t, gen.GenerateCode("story_bad"))

	res, err := newShell().Run(context.Background(), "go build ./...", p.Dir)
	require.Error(t, err)
	assert.True(t, shell.IsExitError(err))
	require.NotNil(t, res)
	assert.NotZero(t, res.ExitCode)
	assert.Contains(t, res.Stderr, "bad.go")
}

func TestShellErrorKinds(t *testing.T) {
	dir := t.TempDir()
	sh := shell.NewShellRunner(shell.WithTimeout(300 * time.Millisecond))

	_, err := sh.Run(context.Background(), "exit 3", dir)
	assert.True(t, shell.IsExitError(err))

	_, err = sh.Run(context.Background(), "definitely-not-a-command-xyz", dir)
	assert.True(t, shell.IsCommandNotFound(err))

	_, err = sh.Run(context.Background(), "sleep 5", dir)
	assert.True(t, shell.IsTimeout(err))
}

func TestShellStreamEx(t *testing.T) {
	dir := t.TempDir()
	sh := newShell().(shell.ErrorShellRunner)
	stdout, stderr, done, err := sh.StreamEx(context.Background(), "echo one; echo two; echo oops >&2; exit 2", dir)
	require.NoError(t, err)

	var wg sync.WaitGroup
	var out, errOut []string
	wg.Add(2)
	go func() {
		defer wg.Done()
		for l := range stdout {
			out = append(out, l)
		}
	}()
	go func() {
		defer wg.Done()
		for l := range stderr {
			errOut = append(errOut, l)
		}
	}()
	wg.Wait()

	assert.Equal(t, []string{"one", "two"}, out)
	assert.Equal(t, []string{"oops"}, errOut)
	assert.True(t, shell.IsExitError(<-done))
}

func TestShellCancelStopsLongCommand(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(100 * time.Millisecond); cancel() }()
	start := time.Now()
	_, err := newShell().Run(ctx, "sleep 10", t.TempDir())
	require.Error(t, err)
	assert.Less(t, time.Since(start), 5*time.Second)
}

func TestCIWorkflowGenerationCommitsToRealGit(t *testing.T) {
	p := newProject(t)
	gen := app.NewCICDGenerator(p.Git)
	gen.SetOutputDir(p.Dir)

	path, err := gen.Generate(app.DefaultCIConfig(), true)
	require.NoError(t, err)
	assert.Equal(t, ".github/workflows/ci.yml", path)

	data, err := os.ReadFile(filepath.Join(p.Dir, path))
	require.NoError(t, err)
	assert.Contains(t, string(data), "actions/checkout")
	assert.Contains(t, trackedFiles(t, p.Dir), path)
	subjects := commitSubjects(t, p.Dir)
	assert.Equal(t, "ci: add GitHub Actions workflow", subjects[len(subjects)-1])
	assert.Empty(t, gitOut(t, p.Dir, "status", "--porcelain"))
}

func TestCIWorkflowRegenerationReportsNothingToCommit(t *testing.T) {
	p := newProject(t)
	gen := app.NewCICDGenerator(p.Git)
	gen.SetOutputDir(p.Dir)
	_, err := gen.Generate(app.DefaultCIConfig(), true)
	require.NoError(t, err)

	_, err = gen.Generate(app.DefaultCIConfig(), true)
	require.Error(t, err)
	assert.ErrorIs(t, err, domain.ErrNothingToCommit)
	assert.Len(t, commitSubjects(t, p.Dir), 2, "лишних коммитов нет")
}
