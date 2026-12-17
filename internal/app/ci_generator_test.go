package app

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRenderWorkflowDefault — стандартный workflow: name, push-триггер,
// checkout, setup-go и шаги Build/Test.
func TestRenderWorkflowDefault(t *testing.T) {
	yamlText, err := RenderWorkflowYAML(DefaultCIConfig())
	require.NoError(t, err)

	assert.Contains(t, yamlText, "name: CI")
	assert.Contains(t, yamlText, "on:\n  - push\n")
	assert.Contains(t, yamlText, "runs-on: ubuntu-latest")
	assert.Contains(t, yamlText, "uses: actions/checkout@v4")
	assert.Contains(t, yamlText, "uses: actions/setup-go@v5")
	assert.Contains(t, yamlText, "go-version: '1.21'")
	assert.Contains(t, yamlText, "- name: Build\n        run: go build ./...")
	assert.Contains(t, yamlText, "- name: Test\n        run: go test ./...")
}

// TestRenderWorkflowCustom — своё имя, триггеры и шаги; команды со
// спецсимволами экранируются одинарными кавычками.
func TestRenderWorkflowCustom(t *testing.T) {
	cfg := CIConfig{
		Name:     "Pipeline",
		Triggers: []string{"push", "pull_request"},
		Steps: []CIStep{
			{Name: "Lint", Run: "golangci-lint run"},
			{Name: "Release", Run: "make build && echo 'done'"},
		},
	}

	yamlText, err := RenderWorkflowYAML(cfg)
	require.NoError(t, err)

	assert.Contains(t, yamlText, "name: Pipeline")
	assert.Contains(t, yamlText, "  - push\n  - pull_request\n")
	// GoVersion пуст — setup-go не добавлен.
	assert.NotContains(t, yamlText, "setup-go")
	assert.Contains(t, yamlText, "- name: Lint")
	// Команда с && и кавычками — в одинарных кавычках с удвоением '.
	assert.Contains(t, yamlText, `run: 'make build && echo ''done'''`)
}

// TestRenderWorkflowNoSteps — конфигурация без шагов → ошибка.
func TestRenderWorkflowNoSteps(t *testing.T) {
	_, err := RenderWorkflowYAML(CIConfig{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "шагов")
}

// TestParseCISteps — разбор диалогового ввода.
func TestParseCISteps(t *testing.T) {
	steps := ParseCISteps("Build: go build ./... ; Test: go test ./...")
	require.Len(t, steps, 2)
	assert.Equal(t, CIStep{Name: "Build", Run: "go build ./..."}, steps[0])
	assert.Equal(t, CIStep{Name: "Test", Run: "go test ./..."}, steps[1])

	// Без имён — «Step N»; разделитель — перевод строки.
	steps = ParseCISteps("go vet ./...\nlint")
	require.Len(t, steps, 2)
	assert.Equal(t, "Step 1", steps[0].Name)
	assert.Equal(t, "go vet ./...", steps[0].Run)
	assert.Equal(t, "Step 2", steps[1].Name)

	// Пустой ввод и мусорные части.
	assert.Empty(t, ParseCISteps(""))
	assert.Empty(t, ParseCISteps(";;  ;"))
}

// TestCICDGeneratorGenerate — запись файла + git-коммит в проект.
func TestCICDGeneratorGenerate(t *testing.T) {
	dir := t.TempDir()
	g := &mockGit{}

	generator := NewCICDGenerator(g)
	generator.SetOutputDir(dir)

	path, err := generator.Generate(DefaultCIConfig(), true)
	require.NoError(t, err)
	assert.Equal(t, ".github/workflows/ci.yml", path)

	// Файл записан на диск.
	data, err := os.ReadFile(filepath.Join(dir, ".github", "workflows", "ci.yml"))
	require.NoError(t, err)
	assert.Contains(t, string(data), "actions/checkout@v4")

	// Коммит сделан с путём к workflow.
	require.Len(t, g.commits, 1)
	assert.Equal(t, "ci: add GitHub Actions workflow", g.commits[0])
	assert.Equal(t, []string{".github/workflows/ci.yml"}, g.files[0])
}

// TestCICDGeneratorNoCommit — commit=false: файл есть, коммита нет.
func TestCICDGeneratorNoCommit(t *testing.T) {
	generator := NewCICDGenerator(&mockGit{})
	generator.SetOutputDir(t.TempDir())

	g2 := &mockGit{}
	gen := NewCICDGenerator(g2)
	gen.SetOutputDir(t.TempDir())

	_, err := gen.Generate(DefaultCIConfig(), false)
	require.NoError(t, err)
	assert.Empty(t, g2.commits)
}
