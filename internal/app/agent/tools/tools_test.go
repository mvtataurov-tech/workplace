// Package tools — независимые unit-тесты базовых инструментов агента:
// каждый инструмент тестируется изолированно (файлы во временных каталогах,
// shell через fake Runner).
package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/shell"
)

// fakeRunner — заглушка ShellExecutor/StreamShellRunner с записью последнего
// вызова: Run отдаёт готовый результат, StreamEx адаптирует его к стримингу
// (построчная отправка в каналы, ошибка завершения в канал done).
type fakeRunner struct {
	result      *shell.ShellResult
	err         error
	lastCmd     string
	lastWorkDir string
}

func (f *fakeRunner) Run(ctx context.Context, command, workDir string) (*shell.ShellResult, error) {
	f.lastCmd = command
	f.lastWorkDir = workDir
	return f.result, f.err
}

// StreamEx — адаптация результата Run к интерфейсу стриминга.
func (f *fakeRunner) StreamEx(ctx context.Context, command, workDir string) (<-chan string, <-chan string, <-chan error, error) {
	f.lastCmd = command
	f.lastWorkDir = workDir

	var outText, errText string
	exitCode := 0
	if f.result != nil {
		outText = f.result.Stdout
		errText = f.result.Stderr
		exitCode = f.result.ExitCode
	}

	stdout := make(chan string)
	stderr := make(chan string)
	done := make(chan error, 1)

	feed := func(ch chan<- string, s string) {
		defer close(ch)
		for _, line := range strings.Split(s, "\n") {
			select {
			case ch <- line:
			case <-ctx.Done():
				return
			}
		}
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); feed(stdout, outText) }()
	go func() { defer wg.Done(); feed(stderr, errText) }()
	go func() {
		wg.Wait()
		switch {
		case f.err != nil:
			done <- f.err
		case exitCode != 0:
			done <- &shell.ExitError{Command: command, ExitCode: exitCode}
		default:
			done <- nil
		}
	}()

	return stdout, stderr, done, nil
}

// --- SafeJoin -------------------------------------------------------------------

func TestSafeJoin(t *testing.T) {
	root := t.TempDir()

	full, err := SafeJoin(root, "a/b.txt")
	require.NoError(t, err)
	require.Equal(t, filepath.Join(root, "a", "b.txt"), full)

	// Абсолютный путь внутри корня — разрешён.
	full, err = SafeJoin(root, filepath.Join(root, "x.go"))
	require.NoError(t, err)
	require.Equal(t, filepath.Join(root, "x.go"), full)

	// Path traversal — отклоняется.
	_, err = SafeJoin(root, "../../etc/passwd")
	require.Error(t, err)

	// Пустой путь.
	_, err = SafeJoin(root, "  ")
	require.Error(t, err)
}

// --- file_read (AGENT-03) ----------------------------------------------------------

func TestFileRead_Tool(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("l1\nl2\nl3"), 0o644))
	tool := NewFileReadTool(dir)

	// Полное чтение.
	res, err := tool.Execute(context.Background(), map[string]any{"path": "a.txt"})
	require.NoError(t, err)
	require.False(t, res.IsError)
	require.Equal(t, "l1\nl2\nl3", res.Output)
	require.Equal(t, 3, res.Metadata["lines_total"])

	// Диапазон строк offset/limit.
	res, err = tool.Execute(context.Background(), map[string]any{
		"path": "a.txt", "offset": float64(1), "limit": float64(1),
	})
	require.NoError(t, err)
	require.Equal(t, "l2", res.Output)

	// Файл не найден — предметная ошибка в ToolResult (цикл не прерывается).
	res, err = tool.Execute(context.Background(), map[string]any{"path": "missing.txt"})
	require.NoError(t, err)
	require.True(t, res.IsError)

	// Отсутствует обязательный аргумент — Go-ошибка.
	_, err = tool.Execute(context.Background(), map[string]any{})
	require.Error(t, err)
}

func TestFileRead_Truncation(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "big.txt"), []byte("0123456789"), 0o644))
	tool := NewFileReadTool(dir)
	tool.MaxBytes = 4

	res, err := tool.Execute(context.Background(), map[string]any{"path": "big.txt"})
	require.NoError(t, err)
	require.Equal(t, "0123", res.Output)
	require.Equal(t, true, res.Metadata["truncated_bytes"])
}

// --- file_write (AGENT-04) ----------------------------------------------------------

func TestFileWrite_Tool(t *testing.T) {
	dir := t.TempDir()
	tool := NewFileWriteTool(dir)

	// Запись с созданием вложенных каталогов.
	res, err := tool.Execute(context.Background(), map[string]any{
		"path": "out/nested/x.txt", "content": "hello",
	})
	require.NoError(t, err)
	require.False(t, res.IsError)

	data, rerr := os.ReadFile(filepath.Join(dir, "out", "nested", "x.txt"))
	require.NoError(t, rerr)
	require.Equal(t, "hello", string(data))

	// Path traversal — отклоняется SafeJoin.
	res, err = tool.Execute(context.Background(), map[string]any{
		"path": "../secret.txt", "content": "evil",
	})
	require.NoError(t, err)
	require.True(t, res.IsError)
	_, rerr = os.ReadFile(filepath.Join(dir, "..", "secret.txt"))
	require.Error(t, rerr)

	// Отсутствует content — Go-ошибка.
	_, err = tool.Execute(context.Background(), map[string]any{"path": "x.txt"})
	require.Error(t, err)
}

// --- file_list (AGENT-05) ----------------------------------------------------------

func TestFileList_Tool(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "b.md"), []byte("# b"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".git"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".git", "config"), []byte("x"), 0o644))

	tool := NewFileListTool(dir)

	// Без фильтра: .git пропускается.
	res, err := tool.Execute(context.Background(), map[string]any{})
	require.NoError(t, err)
	require.Contains(t, res.Output, "a.go")
	require.Contains(t, res.Output, "b.md")
	require.NotContains(t, res.Output, ".git")

	// Glob-фильтр по имени.
	res, err = tool.Execute(context.Background(), map[string]any{"pattern": "*.go"})
	require.NoError(t, err)
	require.Contains(t, res.Output, "a.go")
	require.NotContains(t, res.Output, "b.md")

	// Несуществующий каталог — предметная ошибка.
	res, err = tool.Execute(context.Background(), map[string]any{"dir": "nope"})
	require.NoError(t, err)
	require.True(t, res.IsError)
}

// --- file_search (AGENT-06) ----------------------------------------------------------

func TestFileSearch_Tool(t *testing.T) {
	dir := t.TempDir()
	runner := &fakeRunner{result: &shell.ShellResult{
		Stdout:   "main.go:10:func Run()",
		ExitCode: 0,
	}}
	tool := NewFileSearchTool(dir, runner)

	res, err := tool.Execute(context.Background(), map[string]any{"pattern": "func Run"})
	require.NoError(t, err)
	require.False(t, res.IsError)
	require.Contains(t, res.Output, "main.go:10")

	// Команда собрана через grep -rn с экранированием.
	require.Contains(t, runner.lastCmd, "grep -rn")
	require.Contains(t, runner.lastCmd, "'func Run'")
	require.Equal(t, dir, runner.lastWorkDir)

	// Exit code 1 — «совпадений нет», не ошибка.
	runner.result = &shell.ShellResult{ExitCode: 1}
	res, err = tool.Execute(context.Background(), map[string]any{"pattern": "zzz"})
	require.NoError(t, err)
	require.False(t, res.IsError)
	require.Contains(t, res.Output, "не найдено")

	// Отсутствует pattern — Go-ошибка.
	_, err = tool.Execute(context.Background(), map[string]any{})
	require.Error(t, err)
}

// --- shell_exec (AGENT-07) ----------------------------------------------------------

func TestShellExec_Tool(t *testing.T) {
	dir := t.TempDir()
	runner := &fakeRunner{result: &shell.ShellResult{
		Stdout:   "ok\n",
		ExitCode: 0,
	}}
	tool := NewShellExecTool(dir, runner)

	res, err := tool.Execute(context.Background(), map[string]any{"command": "go test ./..."})
	require.NoError(t, err)
	require.False(t, res.IsError)
	require.Equal(t, "ok", res.Output)
	require.Equal(t, 0, res.Metadata["exit_code"])

	// workdir резолвится относительно корня проекта.
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "sub"), 0o755))
	_, err = tool.Execute(context.Background(), map[string]any{
		"command": "ls", "workdir": "sub",
	})
	require.NoError(t, err)
	require.Equal(t, filepath.Join(dir, "sub"), runner.lastWorkDir)

	// Ненулевой exit code — IsError, но цикл агента не прерывается.
	runner.result = &shell.ShellResult{Stderr: "boom", ExitCode: 2}
	res, err = tool.Execute(context.Background(), map[string]any{"command": "false"})
	require.NoError(t, err)
	require.True(t, res.IsError)
	require.Contains(t, res.Output, "[stderr]")

	// Сбой раннера — тоже предметная ошибка в ToolResult.
	runner.err = context.DeadlineExceeded
	res, err = tool.Execute(context.Background(), map[string]any{"command": "sleep 999"})
	require.NoError(t, err)
	require.True(t, res.IsError)
}

// --- ask_user (AGENT-08) ----------------------------------------------------------

func TestAskUser_Tool(t *testing.T) {
	// Подтверждение с ответом.
	tool := NewAskUserTool(func(q string) (string, bool) { return "да, продолжай", true })
	res, err := tool.Execute(context.Background(), map[string]any{
		"question": "Перезаписать main.go?",
	})
	require.NoError(t, err)
	require.False(t, res.IsError)
	require.Equal(t, "да, продолжай", res.Output)

	// Отклонение пользователем.
	tool = NewAskUserTool(func(q string) (string, bool) { return "", false })
	res, err = tool.Execute(context.Background(), map[string]any{"question": "?"})
	require.NoError(t, err)
	require.Contains(t, res.Output, "отклонил")

	// UI не подключён (nil callback) — предметная ошибка.
	tool = NewAskUserTool(nil)
	res, err = tool.Execute(context.Background(), map[string]any{"question": "?"})
	require.NoError(t, err)
	require.True(t, res.IsError)

	// Отсутствует вопрос — Go-ошибка.
	tool = NewAskUserTool(func(q string) (string, bool) { return "", true })
	_, err = tool.Execute(context.Background(), map[string]any{})
	require.Error(t, err)
}
