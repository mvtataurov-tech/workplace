package git

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newWorkspaceRepo — репозиторий с начальным коммитом для тестов
// изоляции рабочего пространства.
func newWorkspaceRepo(t *testing.T) (*GitManager, string) {
	t.Helper()
	requireGit(t)
	dir := t.TempDir()
	g := NewGitManager(dir)
	require.NoError(t, g.Init())
	writeFile(t, dir, "base.txt", "base\n")
	require.NoError(t, g.Commit("init", []string{"base.txt"}))
	return g, dir
}

func TestGitIsRepoAndHasCommits(t *testing.T) {
	requireGit(t)
	plain := t.TempDir()
	g := NewGitManager(plain)
	assert.False(t, g.IsRepo())
	assert.False(t, g.HasCommits())

	require.NoError(t, g.Init())
	assert.True(t, g.IsRepo())
	assert.False(t, g.HasCommits(), "свежий init — без коммитов")

	writeFile(t, plain, "f.txt", "x")
	require.NoError(t, g.Commit("init", []string{"f.txt"}))
	assert.True(t, g.HasCommits())
}

func TestGitStashPushPop(t *testing.T) {
	g, dir := newWorkspaceRepo(t)

	// Изменения пользователя: tracked-правка и untracked-файл.
	writeFile(t, dir, "base.txt", "user edit\n")
	writeFile(t, dir, "untracked.txt", "user file\n")

	ref, err := g.StashPush("workplace-agent-autostash")
	require.NoError(t, err)
	require.NotEmpty(t, ref)

	// Дерево чистое, включая untracked.
	out, err := g.run("status", "--porcelain")
	require.NoError(t, err)
	assert.Empty(t, out)
	assert.NoFileExists(t, filepath.Join(dir, "untracked.txt"))

	require.NoError(t, g.StashPop(ref))
	data, err := os.ReadFile(filepath.Join(dir, "base.txt"))
	require.NoError(t, err)
	assert.Equal(t, "user edit\n", string(data))
	data, err = os.ReadFile(filepath.Join(dir, "untracked.txt"))
	require.NoError(t, err)
	assert.Equal(t, "user file\n", string(data))

	// Stash применён и удалён.
	out, err = g.run("stash", "list")
	require.NoError(t, err)
	assert.Empty(t, out)
}

func TestGitStashPushCleanTree(t *testing.T) {
	g, _ := newWorkspaceRepo(t)
	ref, err := g.StashPush("workplace-agent-autostash")
	require.NoError(t, err)
	assert.Empty(t, ref, "чистое дерево — stash не создаётся")
	require.NoError(t, g.StashPop(ref), "пустой ref — no-op")
}

func TestGitStashPopByOIDWithForeignStash(t *testing.T) {
	g, dir := newWorkspaceRepo(t)

	writeFile(t, dir, "base.txt", "agent stash\n")
	ref, err := g.StashPush("workplace-agent-autostash")
	require.NoError(t, err)
	require.NotEmpty(t, ref)

	// Поверх добавлен чужой stash — pop по OID должен найти именно свой.
	writeFile(t, dir, "base.txt", "foreign stash\n")
	_, err = g.run("stash", "push", "-m", "foreign")
	require.NoError(t, err)

	require.NoError(t, g.StashPop(ref))
	data, err := os.ReadFile(filepath.Join(dir, "base.txt"))
	require.NoError(t, err)
	assert.Equal(t, "agent stash\n", string(data))

	out, err := g.run("stash", "list")
	require.NoError(t, err)
	assert.Contains(t, out, "foreign", "чужой stash остался нетронутым")
}

func TestGitStashPopNotFound(t *testing.T) {
	g, _ := newWorkspaceRepo(t)
	err := g.StashPop("0000000000000000000000000000000000000000")
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrStashNotFound)
}

func TestGitDeleteBranch(t *testing.T) {
	g, _ := newWorkspaceRepo(t)
	orig, err := g.GetCurrentBranch()
	require.NoError(t, err)

	require.NoError(t, g.CreateBranch("agent/wip-test"))
	require.NoError(t, g.Checkout(orig))
	require.NoError(t, g.DeleteBranch("agent/wip-test", false))

	// Неслитая ветка: -d отказывает, -D удаляет.
	require.NoError(t, g.CreateBranch("agent/wip-unmerged"))
	writeFile(t, g.Path(), "wip.txt", "wip\n")
	require.NoError(t, g.Commit("wip", []string{"wip.txt"}))
	require.NoError(t, g.Checkout(orig))
	assert.Error(t, g.DeleteBranch("agent/wip-unmerged", false))
	require.NoError(t, g.DeleteBranch("agent/wip-unmerged", true))
}

func TestGitMergeAndAbort(t *testing.T) {
	g, dir := newWorkspaceRepo(t)
	orig, err := g.GetCurrentBranch()
	require.NoError(t, err)

	// Быстрое слияние без конфликтов.
	require.NoError(t, g.CreateBranch("agent/wip-ok"))
	writeFile(t, dir, "agent.txt", "agent work\n")
	require.NoError(t, g.Commit("agent work", []string{"agent.txt"}))
	require.NoError(t, g.Checkout(orig))
	require.NoError(t, g.Merge("agent/wip-ok"))
	assert.FileExists(t, filepath.Join(dir, "agent.txt"))
	require.NoError(t, g.DeleteBranch("agent/wip-ok", false))

	// Конфликт: обе ветки правят один файл после точки ветвления.
	require.NoError(t, g.CreateBranch("agent/wip-conflict"))
	require.NoError(t, g.Checkout(orig))
	writeFile(t, dir, "base.txt", "original change\n")
	require.NoError(t, g.Commit("original change", []string{"base.txt"}))
	require.NoError(t, g.Checkout("agent/wip-conflict"))
	writeFile(t, dir, "base.txt", "agent change\n")
	require.NoError(t, g.Commit("agent change", []string{"base.txt"}))
	require.NoError(t, g.Checkout(orig))
	err = g.Merge("agent/wip-conflict")
	require.Error(t, err)
	assert.Contains(t, strings.ToLower(err.Error()), "conflict")

	require.NoError(t, g.MergeAbort())
	data, err := os.ReadFile(filepath.Join(dir, "base.txt"))
	require.NoError(t, err)
	assert.Equal(t, "original change\n", string(data), "abort вернул исходное содержимое")
}

func TestGitCommitAll(t *testing.T) {
	g, dir := newWorkspaceRepo(t)

	// Чистое дерево — нечего коммитить.
	assert.ErrorIs(t, g.CommitAll("empty"), ErrNothingToCommit)

	writeFile(t, dir, "base.txt", "edited\n")
	writeFile(t, dir, "new.txt", "new\n")
	require.NoError(t, g.CommitAll("agent: всё"))

	out, err := g.run("status", "--porcelain")
	require.NoError(t, err)
	assert.Empty(t, out)
	out, err = g.run("log", "-1", "--format=%s")
	require.NoError(t, err)
	assert.Equal(t, "agent: всё", out)
}

func TestGitWorkplaceDirExcluded(t *testing.T) {
	g, dir := newWorkspaceRepo(t)

	// Только служебный каталог — stash не создаётся.
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".workplace", "logs"), 0o755))
	writeFile(t, dir, ".workplace/logs/agent.log", "log\n")
	ref, err := g.StashPush("workplace-agent-autostash")
	require.NoError(t, err)
	assert.Empty(t, ref, ".workplace не считается изменением пользователя")

	// Изменения пользователя + служебный каталог: stash без .workplace.
	writeFile(t, dir, "base.txt", "user edit\n")
	ref, err = g.StashPush("workplace-agent-autostash")
	require.NoError(t, err)
	require.NotEmpty(t, ref)
	assert.FileExists(t, filepath.Join(dir, ".workplace/logs/agent.log"),
		".workplace остаётся на месте во время работы агента")

	// DiscardAll не удаляет .workplace.
	writeFile(t, dir, "agent-file.txt", "agent\n")
	require.NoError(t, g.DiscardAll())
	assert.NoFileExists(t, filepath.Join(dir, "agent-file.txt"))
	assert.FileExists(t, filepath.Join(dir, ".workplace/logs/agent.log"))

	// CommitAll не коммитит .workplace.
	writeFile(t, dir, "code.txt", "agent code\n")
	require.NoError(t, g.CommitAll("agent work"))
	out, err := g.run("ls-tree", "-r", "--name-only", "HEAD")
	require.NoError(t, err)
	assert.NotContains(t, out, ".workplace")
	assert.Contains(t, out, "code.txt")

	require.NoError(t, g.StashPop(ref))
	data, err := os.ReadFile(filepath.Join(dir, "base.txt"))
	require.NoError(t, err)
	assert.Equal(t, "user edit\n", string(data))
}

func TestGitDiscardAll(t *testing.T) {
	g, dir := newWorkspaceRepo(t)

	writeFile(t, dir, "base.txt", "dirty\n")
	writeFile(t, dir, "untracked.txt", "agent file\n")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "sub"), 0o755))
	writeFile(t, dir, "sub/nested.txt", "nested\n")
	// Игнорируемый файл не должен удаляться.
	writeFile(t, dir, ".gitignore", "ignored.txt\n")
	require.NoError(t, g.Commit("ignore", []string{".gitignore"}))
	writeFile(t, dir, "ignored.txt", "keep me\n")

	require.NoError(t, g.DiscardAll())

	data, err := os.ReadFile(filepath.Join(dir, "base.txt"))
	require.NoError(t, err)
	assert.Equal(t, "base\n", string(data))
	assert.NoFileExists(t, filepath.Join(dir, "untracked.txt"))
	assert.NoDirExists(t, filepath.Join(dir, "sub"))
	assert.FileExists(t, filepath.Join(dir, "ignored.txt"))
}
