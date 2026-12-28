package agent

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// --- AGENT-SEC-04/05: песочница --------------------------------------------------

func newTestSandbox(t *testing.T, mutate func(*SecurityPolicy)) (*Sandbox, string) {
	t.Helper()
	root := t.TempDir()
	pol := DefaultSecurityPolicy()
	pol.BlockedPaths = []string{"/etc", "/usr", ".workplace/secrets"}
	if mutate != nil {
		mutate(&pol)
	}
	sb, err := NewSandbox(root, &pol)
	require.NoError(t, err)
	return sb, root
}

func TestSandbox_PathTraversal(t *testing.T) {
	sb, _ := newTestSandbox(t, nil)

	for _, p := range []string{
		"../../etc/passwd",
		"a/../../../escape.txt",
		"cmd/../../../../tmp/evil.sh",
	} {
		_, err := sb.ResolvePath(p)
		require.Error(t, err, p)
		assert.ErrorIs(t, err, ErrBlockedPath, p) // safeJoin: выход за корень
	}

	// Внутренние пути разрешены.
	resolved, err := sb.ResolvePath("cmd/main.go")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(sb.Root(), "cmd", "main.go"), resolved)

	// Нормализация «внутри» корня допустима: a/../b.go остаётся внутри.
	resolved, err = sb.ResolvePath("a/../b.go")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(sb.Root(), "b.go"), resolved)
}

func TestSandbox_BlockedPath(t *testing.T) {
	sb, root := newTestSandbox(t, nil)

	// Заблокированный относительный путь.
	_, err := sb.ResolvePath(".workplace/secrets/token.txt")
	require.ErrorIs(t, err, ErrBlockedPath)
	var bpe *BlockedPathError
	require.True(t, errors.As(err, &bpe))
	assert.Equal(t, ".workplace/secrets", bpe.Pattern)

	// WriteFile в заблокированный путь тоже блокируется — и ничего не создаёт.
	err = sb.WriteFile(".workplace/secrets/token.txt", []byte("tok"), 0o600)
	require.ErrorIs(t, err, ErrBlockedPath)
	_, statErr := os.Stat(filepath.Join(root, ".workplace"))
	assert.True(t, os.IsNotExist(statErr))

	// Соседний путь с общим префиксом не блокируется (проверка через Rel, а не HasPrefix).
	resolved, err := sb.ResolvePath(".workplace/secrets-backup.txt")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(root, ".workplace", "secrets-backup.txt"), resolved)

	// Абсолютный паттерн blocked_paths.
	pol := DefaultSecurityPolicy()
	pol.BlockedPaths = []string{filepath.Join(root, "vault")}
	sb2, err := NewSandbox(root, &pol)
	require.NoError(t, err)
	_, err = sb2.ResolvePath("vault/key.pem")
	require.ErrorIs(t, err, ErrBlockedPath)
}

func TestSandbox_MaxFileSize(t *testing.T) {
	sb, root := newTestSandbox(t, func(p *SecurityPolicy) { p.MaxFileSize = 10 })

	// Превышение лимита — ошибка до записи.
	err := sb.WriteFile("big.txt", []byte(strings.Repeat("a", 11)), 0o644)
	require.ErrorIs(t, err, ErrFileTooLarge)
	var fle *FileTooLargeError
	require.True(t, errors.As(err, &fle))
	assert.Equal(t, int64(11), fle.Size)
	assert.Equal(t, int64(10), fle.Limit)
	_, statErr := os.Stat(filepath.Join(root, "big.txt"))
	assert.True(t, os.IsNotExist(statErr))

	// Ровно лимит — атомарная запись успешна.
	require.NoError(t, sb.WriteFile("ok.txt", []byte("0123456789"), 0o644))
	data, err := os.ReadFile(filepath.Join(root, "ok.txt"))
	require.NoError(t, err)
	assert.Equal(t, "0123456789", string(data))

	// Временных файлов не осталось.
	tmps, err := filepath.Glob(filepath.Join(root, ".ok.txt.tmp-*"))
	require.NoError(t, err)
	assert.Empty(t, tmps)
}

func TestSandbox_SymlinkEscape(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink escape: тест для POSIX")
	}
	sb, root := newTestSandbox(t, nil)

	outside := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(outside, "evil.txt"), []byte("x"), 0o644))
	require.NoError(t, os.Symlink(outside, filepath.Join(root, "link")))

	_, err := sb.ResolvePath("link/evil.txt")
	require.ErrorIs(t, err, ErrSymlinkEscape)

	// Симлинк внутри песочницы разрешается в целевой путь.
	require.NoError(t, os.WriteFile(filepath.Join(root, "target.txt"), []byte("x"), 0o644))
	require.NoError(t, os.Symlink("target.txt", filepath.Join(root, "inner.txt")))
	resolved, err := sb.ResolvePath("inner.txt")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(root, "target.txt"), resolved)
}

func TestSandbox_CheckCommand(t *testing.T) {
	pol := DefaultSecurityPolicy()
	pol.BlockedCommands = []string{`rm -rf /`}
	sb, err := NewSandbox(t.TempDir(), &pol)
	require.NoError(t, err)

	assert.NoError(t, sb.CheckCommand("go test ./..."))
	assert.ErrorIs(t, sb.CheckCommand("rm -rf /"), ErrBlockedCommand)
}

func TestSandbox_TruncateOutput(t *testing.T) {
	sb, _ := newTestSandbox(t, func(p *SecurityPolicy) { p.MaxShellOutput = 50 })

	out, truncated := sb.TruncateOutput(strings.Repeat("x", 200))
	assert.True(t, truncated)
	assert.LessOrEqual(t, len(out), 50)
	assert.Contains(t, out, "[output truncated]")

	short, truncated := sb.TruncateOutput("hello")
	assert.False(t, truncated)
	assert.Equal(t, "hello", short)
}
