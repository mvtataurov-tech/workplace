package shell

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestShellRun — блокирующее выполнение: stdout перехватывается целиком.
func TestShellRun(t *testing.T) {
	runner := NewShellRunner()

	result, err := runner.Run(context.Background(), "echo hello", ".")
	require.NoError(t, err)
	assert.Equal(t, "hello\n", result.Stdout)
	assert.Equal(t, 0, result.ExitCode)
	assert.Greater(t, result.Duration, time.Duration(0))
}

// TestShellStream — построчный стриминг stdout.
func TestShellStream(t *testing.T) {
	runner := NewShellRunner()

	stdout, stderr, err := runner.Stream(context.Background(), "echo hello", ".")
	require.NoError(t, err)

	line := <-stdout
	assert.Equal(t, "hello", line)

	// Поток завершается: каналы закрываются.
	for range stdout {
	}
	for range stderr {
	}
}

// TestShellRunExitCode — ненулевой код возврата даёт *ExitError,
// но результат всё равно возвращается с заполненным ExitCode.
func TestShellRunExitCode(t *testing.T) {
	runner := NewShellRunner()

	result, err := runner.Run(context.Background(), "echo oops >&2; exit 3", ".")
	require.Error(t, err)
	assert.True(t, IsExitError(err))
	assert.Equal(t, 3, result.ExitCode)
	assert.Contains(t, result.Stderr, "oops")
}

// TestShellStreamStderr — stderr стримится отдельным каналом.
func TestShellStreamStderr(t *testing.T) {
	runner := NewShellRunner()

	_, stderr, err := runner.Stream(context.Background(), "echo oops >&2", ".")
	require.NoError(t, err)

	line := <-stderr
	assert.Equal(t, "oops", line)
}

// TestShellStreamMultipleLines — несколько строк приходят по порядку.
func TestShellStreamMultipleLines(t *testing.T) {
	runner := NewShellRunner()

	stdout, stderr, err := runner.Stream(context.Background(), "printf 'a\nb\nc\n'", ".")
	require.NoError(t, err)

	var lines []string
	for line := range stdout {
		lines = append(lines, line)
	}
	assert.Equal(t, []string{"a", "b", "c"}, lines)
	for range stderr {
	}
}

// TestShellCommandNotFound — неизвестная команда: код 127 от shell
// интерпретируется как CommandNotFoundError.
func TestShellCommandNotFound(t *testing.T) {
	runner := NewShellRunner()

	_, err := runner.Run(context.Background(), "workplace-no-such-command-42", ".")
	require.Error(t, err)
	assert.True(t, IsCommandNotFound(err))
}

// TestShellTimeout — таймаут раннера убивает процесс и возвращает *TimeoutError.
func TestShellTimeout(t *testing.T) {
	runner := NewShellRunner(WithTimeout(100 * time.Millisecond))

	start := time.Now()
	_, err := runner.Run(context.Background(), "sleep 5", ".")
	require.Error(t, err)
	assert.True(t, IsTimeout(err))
	assert.Less(t, time.Since(start), 3*time.Second)
}

// TestShellStreamCancel — отмена через context прерывает команду,
// канал done получает ошибку.
func TestShellStreamCancel(t *testing.T) {
	runner := NewShellRunner()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	stdout, _, done, err := runner.StreamEx(ctx, "echo start && sleep 5", ".")
	require.NoError(t, err)

	line := <-stdout
	assert.Equal(t, "start", line)

	cancel()

	select {
	case doneErr := <-done:
		assert.Error(t, doneErr)
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for done channel")
	}
}

// TestShellRunner_StreamExCancellation — отмена по таймауту контекста (100мс)
// у команды «echo start && sleep 10»: exec.CommandContext убивает только shell,
// а sleep удерживает write-энд пайпов. Горутины чтения обязаны завершиться
// (принудительное закрытие read-эндов), канал done получить ошибку, а каналы
// вывода — закрыться. Без защиты утечка горутин висела бы до выхода sleep.
func TestShellRunner_StreamExCancellation(t *testing.T) {
	runner := NewShellRunner()

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	stdout, stderr, done, err := runner.StreamEx(ctx, "echo start && sleep 10", ".")
	require.NoError(t, err)

	// Первая строка приходит до срабатывания таймаута.
	select {
	case line := <-stdout:
		assert.Equal(t, "start", line)
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for first line")
	}

	// После отмены: горутины завершились, done получил ошибку таймаута.
	select {
	case doneErr := <-done:
		require.Error(t, doneErr)
		assert.True(t, IsTimeout(doneErr), "отмена по дедлайну — это TimeoutError")
	case <-time.After(5 * time.Second):
		t.Fatal("утечка горутин: done не пришёл после отмены контекста")
	}

	// Каналы вывода закрыты после завершения читателей (Wait после readers.Wait).
	for range stdout {
	}
	for range stderr {
	}
}

// TestShellWorkDir — команда выполняется в указанной рабочей директории.
func TestShellWorkDir(t *testing.T) {
	runner := NewShellRunner()

	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)

	result, err := runner.Run(context.Background(), "pwd", dir)
	require.NoError(t, err)
	assert.Equal(t, dir+"\n", result.Stdout)
}
