package tools

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/shell"
)

// --- TestShellExec_Success (AGENT-SHELL-01) ---------------------------------------

func TestShellExec_Success(t *testing.T) {
	dir := t.TempDir()
	runner := &fakeRunner{result: &shell.ShellResult{
		Stdout:   "hello\nworld\n",
		Stderr:   "warn: deprecated\n",
		ExitCode: 0,
	}}
	tool := NewShellExecTool(dir, runner)

	res, err := tool.Execute(context.Background(), map[string]any{"command": "echo hello"})
	require.NoError(t, err)
	require.False(t, res.IsError)
	require.Contains(t, res.Output, "hello")
	require.Contains(t, res.Output, "world")
	// stdout и stderr раздельно: stderr под секцией [stderr].
	require.Contains(t, res.Output, "[stderr]")
	require.Contains(t, res.Output, "warn: deprecated")
	require.Equal(t, 0, res.Metadata["exit_code"])
	require.Contains(t, res.Metadata, "duration_ms")
	require.Equal(t, false, res.Metadata["truncated"])

	// workdir резолвится через SafeJoin, timeout принимается.
	_, err = tool.Execute(context.Background(), map[string]any{
		"command": "ls", "workdir": ".", "timeout": float64(5),
	})
	require.NoError(t, err)
	require.Equal(t, dir, runner.lastWorkDir)

	// workdir за пределами корня — предметная ошибка.
	res, err = tool.Execute(context.Background(), map[string]any{
		"command": "ls", "workdir": "../../etc",
	})
	require.NoError(t, err)
	require.True(t, res.IsError)

	// Отсутствует command — Go-ошибка.
	_, err = tool.Execute(context.Background(), map[string]any{})
	require.Error(t, err)
}

// --- TestShellExec_Timeout ----------------------------------------------------------

func TestShellExec_Timeout(t *testing.T) {
	runner := &fakeRunner{err: &shell.TimeoutError{
		Command: "sleep 999",
		Timeout: time.Second,
	}}
	tool := NewShellExecTool(t.TempDir(), runner)

	res, err := tool.Execute(context.Background(), map[string]any{"command": "sleep 999"})
	require.NoError(t, err) // ошибка доставки модели, не сбой инструмента
	require.True(t, res.IsError)
	require.Contains(t, res.Output, "таймаут")
}

// --- TestShellExec_CommandNotFound ---------------------------------------------------

func TestShellExec_CommandNotFound(t *testing.T) {
	// Команда не найдена через канал ошибок завершения (код 127).
	runner := &fakeRunner{err: &shell.CommandNotFoundError{Command: "foo"}}
	tool := NewShellExecTool(t.TempDir(), runner)

	res, err := tool.Execute(context.Background(), map[string]any{"command": "foo --help"})
	require.NoError(t, err)
	require.True(t, res.IsError)
	// Понятное сообщение для LLM.
	require.Contains(t, res.Output, "не найдена")

	// Ошибка ещё на старте (StreamEx вернул ошибку до запуска процесса).
	startErrTool := NewShellExecTool(t.TempDir(), &startErrRunner{
		err: &shell.CommandNotFoundError{Command: "bar"},
	})
	res, err = startErrTool.Execute(context.Background(), map[string]any{"command": "bar"})
	require.NoError(t, err)
	require.True(t, res.IsError)
	require.Contains(t, res.Output, "не найдена")
}

// startErrRunner — заглушка с ошибкой запуска процесса.
type startErrRunner struct {
	err error
}

func (f *startErrRunner) StreamEx(ctx context.Context, command, workDir string) (<-chan string, <-chan string, <-chan error, error) {
	return nil, nil, nil, f.err
}

// --- TestShellExec_OutputTruncation ---------------------------------------------------

func TestShellExec_OutputTruncation(t *testing.T) {
	// ~120 КБ stdout: лимит 100 КБ должен сработать с пометкой.
	line := strings.Repeat("a", 99)
	big := strings.Repeat(line+"\n", 1200)
	runner := &fakeRunner{result: &shell.ShellResult{Stdout: big}}
	tool := NewShellExecTool(t.TempDir(), runner)

	res, err := tool.Execute(context.Background(), map[string]any{"command": "cat big.txt"})
	require.NoError(t, err)
	require.False(t, res.IsError) // команда завершилась успешно — усечение не ошибка
	require.Contains(t, res.Output, "[output truncated]")
	require.Equal(t, true, res.Metadata["truncated"])
	// Вывод ограничен лимитом + пометка (плюс запас на перенос строки).
	require.Less(t, len(res.Output), ShellOutputLimit+1024)
}

// --- Whitelist команд (AGENT-SEC-01) ---------------------------------------------------

func TestShellExec_CommandWhitelist(t *testing.T) {
	dir := t.TempDir()
	runner := &fakeRunner{result: &shell.ShellResult{Stdout: "total 0\n"}}
	tool := NewShellExecTool(dir, runner)
	tool.AllowedCommands = []string{"ls", "git"}

	// Разрешённая базовая команда — выполняется.
	res, err := tool.Execute(context.Background(), map[string]any{"command": "ls -la"})
	require.NoError(t, err)
	require.False(t, res.IsError)

	// Инъекция после «;» — базовая команда rm не в whitelist.
	res, err = tool.Execute(context.Background(), map[string]any{
		"command": "ls -la; rm -rf /",
	})
	require.NoError(t, err)
	require.True(t, res.IsError)
	require.Contains(t, res.Output, "не разрешена")

	// Пустой whitelist — разрешены все.
	tool.AllowedCommands = nil
	res, err = tool.Execute(context.Background(), map[string]any{"command": "rm -rf /"})
	require.NoError(t, err)
	require.False(t, res.IsError)
}
