package git

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// requireGit пропускает тест, если git не установлен в системе.
func requireGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git не найден в PATH — пропускаем")
	}
}

// writeFile — вспомогательный хелпер: пишет файл в репозиторий.
func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644))
}

// =====================================================================
// Тесты инициализации.
// =====================================================================

func TestGitInit(t *testing.T) {
	requireGit(t)

	tempDir := t.TempDir()
	gitMgr := NewGitManager(tempDir)

	err := gitMgr.Init()
	assert.NoError(t, err)

	// Проверяем, что .git создан.
	_, err = os.Stat(filepath.Join(tempDir, ".git"))
	assert.NoError(t, err)
}

func TestGitInitIdempotent(t *testing.T) {
	requireGit(t)

	g := NewGitManager(t.TempDir())
	require.NoError(t, g.Init())
	// Повторный init не должен ломать репозиторий.
	assert.NoError(t, g.Init())
}

// =====================================================================
// Тесты веток и коммитов.
// =====================================================================

func TestGitBranchAndCommit(t *testing.T) {
	requireGit(t)

	tempDir := t.TempDir()
	g := NewGitManager(tempDir)
	require.NoError(t, g.Init())

	// Первый коммит в дефолтной ветке.
	writeFile(t, tempDir, "epic.md", "# Epic\n")
	require.NoError(t, g.Commit("Add epic", []string{"epic.md"}))

	defaultBranch, err := g.GetCurrentBranch()
	require.NoError(t, err)
	assert.NotEmpty(t, defaultBranch)

	// Создаём ветку (CreateBranch сразу переключается на неё).
	require.NoError(t, g.CreateBranch("feature/story"))

	current, err := g.GetCurrentBranch()
	require.NoError(t, err)
	assert.Equal(t, "feature/story", current)

	// Коммит в новой ветке.
	writeFile(t, tempDir, "story.md", "# Story\n")
	require.NoError(t, g.Commit("Add story", []string{"story.md"}))

	// Переключаемся обратно на дефолтную ветку.
	require.NoError(t, g.Checkout(defaultBranch))
	current, err = g.GetCurrentBranch()
	require.NoError(t, err)
	assert.Equal(t, defaultBranch, current)

	// Проверяем через git log --all: коммит «Add story» живёт на другой
	// ветке и в логе текущей (дефолтной) не виден без --all.
	log, err := g.run("log", "--oneline", "--all")
	require.NoError(t, err)
	assert.Contains(t, log, "Add epic")
	assert.Contains(t, log, "Add story")
}

func TestCheckoutNonExistentBranch(t *testing.T) {
	requireGit(t)

	tempDir := t.TempDir()
	g := NewGitManager(tempDir)
	require.NoError(t, g.Init())

	writeFile(t, tempDir, "f.md", "content")
	require.NoError(t, g.Commit("Initial", []string{"f.md"}))

	// Ветки «no-such-branch» не существует — ошибка.
	err := g.Checkout("no-such-branch")
	assert.Error(t, err)
}

func TestCommitNothingToCommit(t *testing.T) {
	requireGit(t)

	tempDir := t.TempDir()
	g := NewGitManager(tempDir)
	require.NoError(t, g.Init())

	writeFile(t, tempDir, "f.md", "content")
	require.NoError(t, g.Commit("Initial", []string{"f.md"}))

	// Второй коммит без изменений — ErrNothingToCommit.
	err := g.Commit("Empty commit", []string{"f.md"})
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrNothingToCommit), "ожидалась ErrNothingToCommit, получено: %v", err)
}

func TestCommitEmptyMessage(t *testing.T) {
	g := NewGitManager(t.TempDir())

	err := g.Commit("   ", nil)
	assert.Error(t, err)
}

// =====================================================================
// Тесты обработки ошибок и логирования.
// =====================================================================

func TestGitNotFound(t *testing.T) {
	g := NewGitManager(t.TempDir())
	g.bin = "workplace-nonexistent-git-binary" // подмена бинарника (тот же пакет)

	err := g.Init()
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrGitNotFound), "ожидался ErrGitNotFound, получено: %v", err)
}

func TestCommandLogging(t *testing.T) {
	requireGit(t)

	var logged []string

	g := NewGitManager(t.TempDir())
	g.SetLogger(func(cmd string) {
		logged = append(logged, cmd)
	})

	require.NoError(t, g.Init())

	// Команды init и настройки автора должны быть в логе.
	joined := strings.Join(logged, "\n")
	assert.Contains(t, joined, "git init")
	assert.Contains(t, joined, "git config user.email")
}

func TestParsePullRequestURL(t *testing.T) {
	pr := parsePullRequestURL("https://github.com/mvtataurov-tech/workplace/pull/42", "Мой PR")

	assert.Equal(t, 42, pr.Number)
	assert.Equal(t, "https://github.com/mvtataurov-tech/workplace/pull/42", pr.URL)
	assert.Equal(t, "open", pr.State)
	assert.Equal(t, "Мой PR", pr.Title)
}

// fakeGH создаёт в PATH поддельный gh, печатающий заданный вывод.
func fakeGH(t *testing.T, stdout, stderr string, exit int) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\n"
	if stdout != "" {
		script += "echo '" + stdout + "'\n"
	}
	if stderr != "" {
		script += "echo '" + stderr + "' >&2\n"
	}
	script += "exit " + strconv.Itoa(exit) + "\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o755))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestPullRequestState(t *testing.T) {
	g := NewGitManager(t.TempDir())

	fakeGH(t, "merged", "", 0)
	state, err := g.PullRequestState("feature/s1")
	require.NoError(t, err)
	assert.Equal(t, "MERGED", state)

	// Разные ветки на сценарий: PullRequestState кэширует результат по ветке,
	// повторный вызов для той же ветки вернул бы закэшированное состояние.
	fakeGH(t, "", `no pull requests found for branch "feature/s2"`, 1)
	state, err = g.PullRequestState("feature/s2")
	require.NoError(t, err)
	assert.Equal(t, "", state)

	fakeGH(t, "", "HTTP 500", 1)
	_, err = g.PullRequestState("feature/s3")
	assert.Error(t, err)

	_, err = g.PullRequestState(" ")
	assert.Error(t, err)
}
