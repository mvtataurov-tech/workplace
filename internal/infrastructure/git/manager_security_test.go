// Тест безопасности GitManager.Commit: автоматический коммит идёт с
// --no-verify и не запускает pre-commit хуки репозитория (непроверенный
// код из .git/hooks при автогенерации).
package git

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestGitCommitNoVerify — три уровня проверки:
//  1. сгенерированная команда содержит --no-verify (лог команд);
//  2. саботированный pre-commit хук (exit 1 + файл-маркер) не блокирует
//     Commit и не выполняется;
//  3. для сравнения: обычный git commit тем же хуком блокируется.
func TestGitCommitNoVerify(t *testing.T) {
	requireGit(t)

	dir := t.TempDir()
	g := NewGitManager(dir)
	require.NoError(t, g.Init())

	var logged []string
	g.SetLogger(func(cmd string) { logged = append(logged, cmd) })

	// Саботированный pre-commit хук: оставляет маркер и валит коммит.
	hook := filepath.Join(dir, ".git", "hooks", "pre-commit")
	require.NoError(t, os.MkdirAll(filepath.Dir(hook), 0o755))
	require.NoError(t, os.WriteFile(hook, []byte("#!/bin/sh\ntouch HOOK_RAN\nexit 1\n"), 0o755))

	writeFile(t, dir, "f.md", "content")
	require.NoError(t, g.Commit("Initial", []string{"f.md"}))

	// 1. Команда сгенерирована с --no-verify.
	assert.Contains(t, strings.Join(logged, "\n"), "git commit --no-verify -m Initial")

	// 2. Хук не выполнялся: маркера нет, коммит прошёл.
	_, err := os.Stat(filepath.Join(dir, "HOOK_RAN"))
	assert.True(t, os.IsNotExist(err), "pre-commit хук не должен запускаться при автокоммите")

	// 3. Для сравнения: обычный git commit (без --no-verify) тем же хуком
	//    блокируется — значит хук вообще рабочий, а не просто битый.
	writeFile(t, dir, "g.md", "content2")
	_, err = g.run("add", "--", "g.md")
	require.NoError(t, err)
	_, err = g.run("commit", "-m", "With hooks")
	assert.Error(t, err)
}
