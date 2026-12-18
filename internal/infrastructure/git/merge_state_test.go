package git

import (
	"errors"
	"os/exec"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestGitManager_MergeConflict симулирует слияние с конфликтом: две ветки
// меняют одну строку, «git merge» завершается ошибкой и репозиторий входит
// в состояние MERGING. Commit обязан вернуть ErrGitMergeConflict (а не
// коммитить маркеры конфликтов вслепую), чтобы TUI мог предупредить
// пользователя.
func TestGitManager_MergeConflict(t *testing.T) {
	requireGit(t)

	dir := t.TempDir()
	g := NewGitManager(dir)
	require.NoError(t, g.Init())

	// Базовый коммит в дефолтной ветке.
	writeFile(t, dir, "conflict.md", "base\n")
	require.NoError(t, g.Commit("Initial", []string{"conflict.md"}))
	defaultBranch, err := g.GetCurrentBranch()
	require.NoError(t, err)

	// Ветка feature: правим строку и коммитим.
	require.NoError(t, g.CreateBranch("feature/conflict"))
	writeFile(t, dir, "conflict.md", "feature\n")
	require.NoError(t, g.Commit("Feature change", []string{"conflict.md"}))

	// Возврат в дефолтную ветку: та же строка меняется иначе.
	require.NoError(t, g.Checkout(defaultBranch))
	writeFile(t, dir, "conflict.md", "main\n")
	require.NoError(t, g.Commit("Main change", []string{"conflict.md"}))

	// Слияние с конфликтом: git возвращает ненулевой код,
	// репозиторий остаётся в состоянии MERGING (MERGE_HEAD создан).
	merge := exec.Command("git", "merge", "feature/conflict")
	merge.Dir = dir
	require.Error(t, merge.Run(), "merge обязан завершиться конфликтом")

	// Попытка закоммитить посреди слияния → ErrGitMergeConflict.
	writeFile(t, dir, "conflict.md", "resolved\n")
	err = g.Commit("Resolve conflict", []string{"conflict.md"})
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrGitMergeConflict),
		"ожидался ErrGitMergeConflict, получено: %v", err)

	// Репозиторий при этом остаётся рабочим деревом.
	out, err := g.run("rev-parse", "--is-inside-work-tree")
	require.NoError(t, err)
	assert.Equal(t, "true", out)
}

// TestGitManager_CommitNotGitRepo — Commit в директории без .git
// возвращает ErrNotGitRepo (а не непонятную ошибку от самого git).
func TestGitManager_CommitNotGitRepo(t *testing.T) {
	requireGit(t)

	dir := t.TempDir() // ни Init, ни .git
	writeFile(t, dir, "loose.md", "content\n")

	g := NewGitManager(dir)
	err := g.Commit("Sloppy commit", []string{"loose.md"})
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrNotGitRepo),
		"ожидался ErrNotGitRepo, получено: %v", err)
}
