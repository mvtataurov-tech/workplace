package tools

import (
	"context"
	"fmt"
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/git"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/shell"
)

// fakeCommitter — заглушка GitManager для git_commit.
type fakeCommitter struct {
	lastMessage string
	lastFiles   []string
	err         error
}

func (f *fakeCommitter) Commit(message string, files []string) error {
	f.lastMessage = message
	f.lastFiles = files
	return f.err
}

// --- git_commit (AGENT-GIT-03) --------------------------------------------------------

func TestGitCommit_Success(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(dir+"/a.go", []byte("package a"), 0o644))

	runner := &fakeRunner{result: &shell.ShellResult{Stdout: "deadbeef1234\n"}}
	committer := &fakeCommitter{}
	tool := NewGitCommitTool(dir, runner, committer)

	res, err := tool.Execute(context.Background(), map[string]any{
		"message": "feat: добавлен a.go",
		"files":   []any{"a.go"},
	})
	require.NoError(t, err)
	require.False(t, res.IsError)
	require.Contains(t, res.Output, "deadbeef1234")
	require.Equal(t, "deadbeef1234", res.Metadata["commit"])

	// Сообщение и файлы дошли до GitManager без изменений.
	require.Equal(t, "feat: добавлен a.go", committer.lastMessage)
	require.Equal(t, []string{"a.go"}, committer.lastFiles)

	// rev-parse HEAD вызван в каталоге проекта.
	require.Contains(t, runner.lastCmd, "rev-parse HEAD")
	require.Equal(t, dir, runner.lastWorkDir)

	// Пустой files — коммит только проиндексированного.
	res, err = tool.Execute(context.Background(), map[string]any{"message": "chore"})
	require.NoError(t, err)
	require.False(t, res.IsError)
	require.Empty(t, committer.lastFiles)

	// Отсутствует message — Go-ошибка.
	_, err = tool.Execute(context.Background(), map[string]any{})
	require.Error(t, err)
}

func TestGitCommit_EmptyMessage(t *testing.T) {
	dir := t.TempDir()
	runner := &fakeRunner{result: &shell.ShellResult{}}
	committer := &fakeCommitter{}
	tool := NewGitCommitTool(dir, runner, committer)

	res, err := tool.Execute(context.Background(), map[string]any{"message": "   "})
	require.NoError(t, err)
	require.True(t, res.IsError)
	require.Contains(t, res.Output, "пустое сообщение")
	// До GitManager дело не дошло.
	require.Equal(t, "", committer.lastMessage)
}

func TestGitCommit_Errors(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(dir+"/a.go", []byte("package a"), 0o644))
	runner := &fakeRunner{result: &shell.ShellResult{}}

	// Несуществующий файл и path traversal — предметная ошибка до коммита.
	committer := &fakeCommitter{}
	tool := NewGitCommitTool(dir, runner, committer)
	res, err := tool.Execute(context.Background(), map[string]any{
		"message": "feat: x",
		"files":   []any{"nope.go", "../evil.go"},
	})
	require.NoError(t, err)
	require.True(t, res.IsError)
	require.Contains(t, res.Output, "не найдены")

	// Нечего коммитить — понятное сообщение (errors.Is сквозь обёртку).
	committer.err = fmt.Errorf("обёртка: %w", git.ErrNothingToCommit)
	res, err = tool.Execute(context.Background(), map[string]any{"message": "feat: x"})
	require.NoError(t, err)
	require.True(t, res.IsError)
	require.Contains(t, res.Output, "нечего коммитить")
}

// --- git_status (AGENT-GIT-01) ----------------------------------------------------------

func TestGitStatus_Tool(t *testing.T) {
	dir := t.TempDir()
	runner := &fakeRunner{result: &shell.ShellResult{
		Stdout:   " M a.go\n?? b.go\n",
		ExitCode: 0,
	}}
	tool := NewGitStatusTool(dir, runner)

	res, err := tool.Execute(context.Background(), map[string]any{})
	require.NoError(t, err)
	require.False(t, res.IsError)
	require.Contains(t, res.Output, " M a.go")
	require.Contains(t, res.Output, "?? b.go")
	require.Equal(t, 2, res.Metadata["changed"])
	require.Equal(t, "git status --porcelain", runner.lastCmd)
	require.Equal(t, dir, runner.lastWorkDir)

	// Чистое дерево.
	runner.result = &shell.ShellResult{Stdout: ""}
	res, err = tool.Execute(context.Background(), map[string]any{})
	require.NoError(t, err)
	require.Contains(t, res.Output, "чистое")

	// Сбой команды — предметная ошибка.
	runner.err = fmt.Errorf("git: not found")
	res, err = tool.Execute(context.Background(), map[string]any{})
	require.NoError(t, err)
	require.True(t, res.IsError)
}

// --- git_diff (AGENT-GIT-02) -------------------------------------------------------------

func TestGitDiff_Tool(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(dir+"/sub", 0o755))
	require.NoError(t, os.WriteFile(dir+"/sub/a.go", []byte("package sub"), 0o644))

	runner := &fakeRunner{result: &shell.ShellResult{
		Stdout:   "--- a/sub/a.go\n+++ b/sub/a.go\n@@ -1 +1 @@\n",
		ExitCode: 0,
	}}
	tool := NewGitDiffTool(dir, runner)

	// Без пути — полный diff.
	res, err := tool.Execute(context.Background(), map[string]any{})
	require.NoError(t, err)
	require.False(t, res.IsError)
	require.Equal(t, "git diff", runner.lastCmd)
	require.Contains(t, res.Output, "@@")

	// С путём — фильтр и экранирование.
	res, err = tool.Execute(context.Background(), map[string]any{"path": "sub/a.go"})
	require.NoError(t, err)
	require.False(t, res.IsError)
	require.Contains(t, runner.lastCmd, "git diff -- 'sub/a.go'")

	// Path traversal — отклоняется.
	res, err = tool.Execute(context.Background(), map[string]any{"path": "../../etc/passwd"})
	require.NoError(t, err)
	require.True(t, res.IsError)
}

// --- git_log (AGENT-GIT-04) ---------------------------------------------------------------

func TestGitLog_Tool(t *testing.T) {
	dir := t.TempDir()
	runner := &fakeRunner{result: &shell.ShellResult{
		Stdout:   "abc1234 первый коммит\ndef5678 второй\n",
		ExitCode: 0,
	}}
	tool := NewGitLogTool(dir, runner)

	// По умолчанию n = 10.
	res, err := tool.Execute(context.Background(), map[string]any{})
	require.NoError(t, err)
	require.False(t, res.IsError)
	require.Contains(t, runner.lastCmd, "git log --oneline -n 10")
	require.Equal(t, 2, res.Metadata["commits"])

	// Явное n.
	_, err = tool.Execute(context.Background(), map[string]any{"n": float64(5)})
	require.NoError(t, err)
	require.Contains(t, runner.lastCmd, "-n 5")

	// Clamp сверху.
	_, err = tool.Execute(context.Background(), map[string]any{"n": float64(1000)})
	require.NoError(t, err)
	require.Contains(t, runner.lastCmd, "-n 100")
}
