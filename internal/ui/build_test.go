package ui

import (
	"context"
	"errors"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/shell"
)

// fakeShellRunner — заглушка Shell Runner с заданным выводом.
type fakeShellRunner struct {
	stdout   []string
	stderr   []string
	doneErr  error
	startErr error
}

func (f *fakeShellRunner) Run(ctx context.Context, command, workDir string) (*shell.ShellResult, error) {
	return &shell.ShellResult{Command: command}, nil
}

func (f *fakeShellRunner) Stream(ctx context.Context, command, workDir string) (<-chan string, <-chan string, error) {
	stdout, stderr, _, err := f.StreamEx(ctx, command, workDir)
	return stdout, stderr, err
}

func (f *fakeShellRunner) StreamEx(ctx context.Context, command, workDir string) (<-chan string, <-chan string, <-chan error, error) {
	if f.startErr != nil {
		return nil, nil, nil, f.startErr
	}

	stdout := make(chan string)
	stderr := make(chan string)
	done := make(chan error, 1)

	go func() {
		for _, l := range f.stdout {
			stdout <- l
		}
		close(stdout)
	}()
	go func() {
		for _, l := range f.stderr {
			stderr <- l
		}
		close(stderr)
	}()
	go func() { done <- f.doneErr }()

	return stdout, stderr, done, nil
}

var _ shell.ErrorShellRunner = (*fakeShellRunner)(nil)

// drainBuild прокручивает сообщения BuildModel до buildDoneMsg.
func drainBuild(t *testing.T, b *BuildModel, first tea.Msg) {
	t.Helper()
	msg := first
	for i := 0; i < 100; i++ {
		// Update возвращает значение BuildModel — присваиваем через указатель.
		updated, next := b.Update(msg)
		*b = updated
		if _, ok := msg.(buildDoneMsg); ok {
			return // завершение тоже применено к модели (Running → false)
		}
		require.NotNil(t, next, "ожидалось следующее сообщение")
		msg = next()
	}
	t.Fatal("сборка не завершилась")
}

// TestBuildModelStreamsLines — строки stdout/stderr доставляются в панель,
// после завершения Running() == false.
func TestBuildModelStreamsLines(t *testing.T) {
	runner := &fakeShellRunner{
		stdout: []string{"line1", "line2"},
		stderr: []string{"warn"},
	}
	b := NewBuildModel(runner)

	cmd := b.Start("echo hi", ".")
	require.NotNil(t, cmd)
	assert.True(t, b.Running())

	drainBuild(t, &b, cmd())

	assert.False(t, b.Running())
	var texts []string
	for _, l := range b.lines {
		texts = append(texts, l.text)
	}
	// stdout и stderr идут независимыми каналами — порядок между ними не гарантирован.
	assert.ElementsMatch(t, []string{"line1", "line2", "warn"}, texts)
}

// TestBuildModelStartError — ошибка запуска (процесс не стартовал)
// доставляется как buildDoneMsg с ошибкой.
func TestBuildModelStartError(t *testing.T) {
	runner := &fakeShellRunner{startErr: errors.New("command not found")}
	b := NewBuildModel(runner)

	msg := b.Start("boom", ".")()
	done, ok := msg.(buildDoneMsg)
	require.True(t, ok)
	assert.Error(t, done.err)

	updated, next := b.Update(msg)
	b = updated
	assert.False(t, b.Running())
	assert.Nil(t, next)
}

// TestBuildModelView — отрисовка панели не паникует и содержит вывод.
func TestBuildModelView(t *testing.T) {
	runner := &fakeShellRunner{stdout: []string{"ok"}}
	b := NewBuildModel(runner)

	drainBuild(t, &b, b.Start("echo ok", ".")())

	view := b.View(40, 12, true)
	assert.Contains(t, view, "ok")
	assert.Contains(t, view, "Build")
}

// TestParseBuildCommand — разбор chat-команд запуска сборки.
func TestParseBuildCommand(t *testing.T) {
	tests := []struct {
		input string
		want  string
		ok    bool
	}{
		{"build", DefaultBuildCommand, true},
		{":build", DefaultBuildCommand, true},
		{"собрать", DefaultBuildCommand, true},
		{"BUILD", DefaultBuildCommand, true},
		{"build npm run build", "npm run build", true},
		{":build go test ./...", "go test ./...", true},
		{"собрать make deploy", "make deploy", true},
		{"hello world", "", false},
		{"утверждаю", "", false},
	}

	for _, tt := range tests {
		got, ok := parseBuildCommand(tt.input)
		assert.Equal(t, tt.ok, ok, "input: %q", tt.input)
		assert.Equal(t, tt.want, got, "input: %q", tt.input)
	}
}

// TestDefaultBuildCommandFromEnv — команда сборки берётся из окружения.
func TestDefaultBuildCommandFromEnv(t *testing.T) {
	t.Setenv("WORKPLACE_BUILD_CMD", "make build")
	assert.Equal(t, "make build", defaultBuildCommand())

	t.Setenv("WORKPLACE_BUILD_CMD", "")
	assert.Equal(t, DefaultBuildCommand, defaultBuildCommand())
}
