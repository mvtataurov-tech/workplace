package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/shell"
)

// fakeRunner запоминает команды и отвечает заготовленными результатами.
type fakeRunner struct {
	commands []string
	dirs     []string
	// reply возвращает результат по тексту команды; nil — успех без вывода.
	reply func(command string) (*shell.ShellResult, error)
}

func (f *fakeRunner) Run(_ context.Context, command, workDir string) (*shell.ShellResult, error) {
	f.commands = append(f.commands, command)
	f.dirs = append(f.dirs, workDir)
	if f.reply != nil {
		return f.reply(command)
	}
	return &shell.ShellResult{Command: command}, nil
}

// allTools — lookPath, находящий любой инструмент.
func allTools(name string) (string, error) { return name, nil }

func newTestValidator(r shellRunner, look func(string) (string, error)) *CodeValidator {
	v := NewCodeValidator(r)
	v.lookPath = look
	return v
}

func TestValidatorRunsLintersPerLanguage(t *testing.T) {
	tests := []struct {
		lang  domain.Language
		files []string
		want  []string // подстроки команд по порядку
		setup []string // файлы в каталоге
	}{
		{domain.Go, []string{"main.go"}, []string{"gofmt -l -w main.go", "go vet ./..."}, []string{"go.mod"}},
		{domain.Python, []string{"app/main.py"}, []string{"black --quiet app/main.py", "flake8 app/main.py"}, nil},
		{domain.JavaScript, []string{"src/a.js", "src/b.js"}, []string{"prettier --write src/a.js src/b.js", "eslint src/a.js src/b.js"}, nil},
		{domain.TypeScript, []string{"src/a.ts"}, []string{"prettier --write src/a.ts", "eslint src/a.ts"}, nil},
		{domain.Rust, []string{"src/lib.rs"}, []string{"rustfmt --edition 2021 src/lib.rs", "cargo clippy"}, []string{"Cargo.toml"}},
	}
	for _, tc := range tests {
		t.Run(string(tc.lang), func(t *testing.T) {
			dir := t.TempDir()
			for _, f := range tc.setup {
				require.NoError(t, os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o644))
			}
			r := &fakeRunner{}
			report := newTestValidator(r, allTools).Validate(context.Background(), tc.lang, dir, tc.files)

			require.Len(t, r.commands, len(tc.want), r.commands)
			for i, want := range tc.want {
				assert.Contains(t, r.commands[i], want)
				assert.Equal(t, dir, r.dirs[i])
			}
			assert.False(t, report.Failed())
			for _, s := range report.Steps {
				assert.Equal(t, StepPassed, s.Status, s.Name)
			}
		})
	}
}

func TestValidatorJavaHasNoSteps(t *testing.T) {
	r := &fakeRunner{}
	report := newTestValidator(r, allTools).Validate(context.Background(), domain.Java, t.TempDir(), []string{"A.java"})
	assert.Empty(t, report.Steps)
	assert.Empty(t, r.commands)
	assert.False(t, report.Failed())
}

func TestValidatorMissingToolIsSkipped(t *testing.T) {
	r := &fakeRunner{}
	none := func(string) (string, error) { return "", errors.New("not found") }
	report := newTestValidator(r, none).Validate(context.Background(), domain.Python, t.TempDir(), []string{"main.py"})

	assert.Empty(t, r.commands)
	require.Len(t, report.Steps, 2)
	for _, s := range report.Steps {
		assert.Equal(t, StepSkipped, s.Status)
		assert.Contains(t, s.Output, "не найден")
	}
	assert.False(t, report.Failed())
}

func TestValidatorFindsToolInNodeModules(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "node_modules", ".bin")
	require.NoError(t, os.MkdirAll(bin, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(bin, "eslint"), []byte("#!/bin/sh\n"), 0o755))

	r := &fakeRunner{}
	none := func(string) (string, error) { return "", errors.New("not found") }
	report := newTestValidator(r, none).Validate(context.Background(), domain.JavaScript, dir, []string{"a.js"})

	require.Len(t, r.commands, 1) // prettier не установлен — пропущен, eslint найден локально
	assert.Contains(t, r.commands[0], filepath.Join("node_modules", ".bin", "eslint"))
	assert.Equal(t, StepSkipped, report.Steps[0].Status)
	assert.Equal(t, StepPassed, report.Steps[1].Status)
}

func TestValidatorLintFailure(t *testing.T) {
	r := &fakeRunner{reply: func(cmd string) (*shell.ShellResult, error) {
		if strings.HasPrefix(cmd, "flake8") {
			return &shell.ShellResult{Command: cmd, Stdout: "main.py:1:1: F401 'os' imported but unused\n", ExitCode: 1},
				&shell.ExitError{Command: cmd, ExitCode: 1}
		}
		return &shell.ShellResult{Command: cmd}, nil
	}}
	report := newTestValidator(r, allTools).Validate(context.Background(), domain.Python, t.TempDir(), []string{"main.py"})

	require.Len(t, report.Steps, 2)
	assert.Equal(t, StepPassed, report.Steps[0].Status)
	assert.Equal(t, StepFailed, report.Steps[1].Status)
	assert.Contains(t, report.Steps[1].Output, "F401")
	assert.True(t, report.Failed())
	assert.Contains(t, report.String(), "[failed] flake8")
}

func TestValidatorFormatterFixed(t *testing.T) {
	r := &fakeRunner{reply: func(cmd string) (*shell.ShellResult, error) {
		if strings.HasPrefix(cmd, "gofmt") {
			return &shell.ShellResult{Command: cmd, Stdout: "main.go\n"}, nil // gofmt -l: файл переписан
		}
		return &shell.ShellResult{Command: cmd}, nil
	}}
	report := newTestValidator(r, allTools).Validate(context.Background(), domain.Go, t.TempDir(), []string{"main.go"})
	assert.Equal(t, StepFixed, report.Steps[0].Status)
	assert.False(t, report.Failed())
}

func TestValidatorCommandNotFoundFromShell(t *testing.T) {
	r := &fakeRunner{reply: func(cmd string) (*shell.ShellResult, error) {
		return &shell.ShellResult{Command: cmd, ExitCode: 127}, &shell.CommandNotFoundError{Command: cmd}
	}}
	report := newTestValidator(r, allTools).Validate(context.Background(), domain.Python, t.TempDir(), []string{"main.py"})
	for _, s := range report.Steps {
		assert.Equal(t, StepSkipped, s.Status)
	}
}

func TestValidatorSkipsStepsWithoutMatchingFilesOrNeeds(t *testing.T) {
	r := &fakeRunner{}
	// Нет go.mod: go vet пропускается; README.md не проверяется gofmt.
	report := newTestValidator(r, allTools).Validate(context.Background(), domain.Go, t.TempDir(), []string{"README.md"})
	assert.Empty(t, r.commands)
	require.Len(t, report.Steps, 2)
	assert.Equal(t, StepSkipped, report.Steps[0].Status)
	assert.Contains(t, report.Steps[1].Output, "go.mod")
}

func TestQuoteArg(t *testing.T) {
	assert.Equal(t, "main.go", quoteArg("main.go"))
	assert.Equal(t, "'my file.go'", quoteArg("my file.go"))
	assert.Equal(t, `'a'\''b; rm -rf'`, quoteArg("a'b; rm -rf"))
	assert.Equal(t, "''", quoteArg(""))
}

// Реальный gofmt переписывает код (интеграция; без gofmt — пропуск).
func TestValidatorRealGofmt(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "main.go")
	require.NoError(t, os.WriteFile(path, []byte("package main\nfunc main(){}\n"), 0o644))

	v := NewCodeValidator(nil)
	if _, err := v.lookPath("gofmt"); err != nil {
		t.Skip("gofmt не установлен")
	}
	report := v.Validate(context.Background(), domain.Go, dir, []string{"main.go"})
	assert.Equal(t, StepFixed, report.Steps[0].Status, report.String())

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(data), "func main() {}")
}
