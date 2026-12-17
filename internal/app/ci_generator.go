package app

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// WorkflowPath — путь к workflow-файлу относительно корня проекта.
const WorkflowPath = ".github/workflows/ci.yml"

// DefaultGoVersion — версия Go для шага setup-go в сгенерированном workflow.
const DefaultGoVersion = "1.21"

// CIStep — один шаг job'а GitHub Actions.
type CIStep struct {
	Name string // отображаемое имя шага (пусто → «Step N»)
	Run  string // shell-команда шага
}

// CIConfig — конфигурация генерации workflow.
type CIConfig struct {
	Name      string   // имя workflow (по умолчанию «CI»)
	Triggers  []string // события секции on: (по умолчанию [push])
	GoVersion string   // версия для setup-go (пусто → шаг не добавляется)
	Steps     []CIStep // шаги job'а build после checkout
}

// DefaultCIConfig — стандартная конфигурация Go-проекта:
// push-триггер, setup-go, сборка и тесты.
func DefaultCIConfig() CIConfig {
	return CIConfig{
		Name:      "CI",
		Triggers:  []string{"push"},
		GoVersion: DefaultGoVersion,
		Steps: []CIStep{
			{Name: "Build", Run: "go build ./..."},
			{Name: "Test", Run: "go test ./..."},
		},
	}
}

// normalize заполняет значения по умолчанию и валидирует конфигурацию.
// Вызывается внутри RenderWorkflowYAML, поэтому публичные методы
// могут не вызывать его явно.
func (c *CIConfig) normalize() error {
	c.Name = strings.TrimSpace(c.Name)
	if c.Name == "" {
		c.Name = "CI"
	}

	if len(c.Triggers) == 0 {
		c.Triggers = []string{"push"}
	}
	triggers := make([]string, 0, len(c.Triggers))
	for _, t := range c.Triggers {
		if t = strings.TrimSpace(t); t != "" {
			triggers = append(triggers, t)
		}
	}
	c.Triggers = triggers

	// Шаги: пустые run пропускаем, пустые имена дополняем «Step N».
	steps := make([]CIStep, 0, len(c.Steps))
	for i, s := range c.Steps {
		s.Name = strings.TrimSpace(s.Name)
		s.Run = strings.TrimSpace(s.Run)
		if s.Run == "" {
			continue
		}
		if s.Name == "" {
			s.Name = fmt.Sprintf("Step %d", i+1)
		}
		steps = append(steps, s)
	}
	c.Steps = steps

	if len(c.Steps) == 0 {
		return fmt.Errorf("app: ci: не задано ни одного шага")
	}
	return nil
}

// --- Генератор -------------------------------------------------------------

// CICDGenerator генерирует GitHub Actions workflow (.github/workflows/ci.yml)
// из конфигурации, записывает файл в проект и (опционально) фиксирует его
// git-коммитом. Конфигурация приходит из диалога с пользователем в TUI
// (chat-команда «ci») или из DefaultCIConfig.
type CICDGenerator struct {
	git       gitCommitter // git-менеджер для коммита workflow (nil → без коммита)
	outputDir string       // корень проекта (по умолчанию ".")
}

// NewCICDGenerator создаёт генератор workflow. g может быть nil —
// тогда коммит пропускается (файл всё равно записывается).
func NewCICDGenerator(g gitCommitter) *CICDGenerator {
	return &CICDGenerator{git: g, outputDir: "."}
}

// SetOutputDir задаёт корень проекта для записи workflow.
func (g *CICDGenerator) SetOutputDir(dir string) {
	if dir != "" {
		g.outputDir = dir
	}
}

// Generate рендерит YAML, пишет .github/workflows/ci.yml в проект и,
// если commit == true, делает git-коммит «ci: add GitHub Actions workflow».
// Возвращает путь к файлу (slash-separated).
func (g *CICDGenerator) Generate(cfg CIConfig, commit bool) (string, error) {
	// 1. Рендер YAML (нормализация конфигурации — внутри).
	yamlText, err := RenderWorkflowYAML(cfg)
	if err != nil {
		return "", err
	}

	// 2. Запись файла (создаём .github/workflows при необходимости).
	path := filepath.Join(g.outputDir, WorkflowPath)
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", fmt.Errorf("app: ci: создание директории %q: %w", dir, err)
		}
	}
	if err := os.WriteFile(path, []byte(yamlText), 0o644); err != nil {
		return "", fmt.Errorf("app: ci: запись файла %q: %w", path, err)
	}

	// 3. Git-коммит workflow.
	if commit && g.git != nil {
		message := "ci: add GitHub Actions workflow"
		files := []string{filepath.ToSlash(filepath.Join(g.outputDir, WorkflowPath))}
		if err := g.git.Commit(message, files); err != nil {
			return filepath.ToSlash(path), fmt.Errorf("app: ci: git commit %q: %w", message, err)
		}
	}

	return filepath.ToSlash(path), nil
}

// RenderWorkflowYAML рендерит содержимое workflow-файла (чистая функция,
// удобна для тестов). Структура: name → on → jobs.build с checkout,
// опциональным setup-go и пользовательскими шагами.
func RenderWorkflowYAML(cfg CIConfig) (string, error) {
	if err := cfg.normalize(); err != nil {
		return "", err
	}

	var b strings.Builder
	b.WriteString("# Сгенерировано workplace TUI (команда «ci»).\n")
	fmt.Fprintf(&b, "name: %s\n", yamlScalar(cfg.Name))

	b.WriteString("on:\n")
	for _, trigger := range cfg.Triggers {
		fmt.Fprintf(&b, "  - %s\n", yamlScalar(trigger))
	}

	b.WriteString("jobs:\n")
	b.WriteString("  build:\n")
	b.WriteString("    runs-on: ubuntu-latest\n")
	b.WriteString("    steps:\n")
	b.WriteString("      - uses: actions/checkout@v4\n")

	if cfg.GoVersion != "" {
		b.WriteString("      - name: Setup Go\n")
		b.WriteString("        uses: actions/setup-go@v5\n")
		b.WriteString("        with:\n")
		// Версия всегда в одинарных кавычках: без них YAML парсит
		// «1.20» как число (float), а не строку.
		fmt.Fprintf(&b, "          go-version: '%s'\n",
			strings.ReplaceAll(cfg.GoVersion, "'", "''"))
	}

	for _, step := range cfg.Steps {
		fmt.Fprintf(&b, "      - name: %s\n", yamlScalar(step.Name))
		fmt.Fprintf(&b, "        run: %s\n", yamlScalar(step.Run))
	}

	return b.String(), nil
}

// --- Разбор диалогового ввода ------------------------------------------------

// ParseCISteps разбирает ввод пользователя в диалоге CI:
// шаги разделяются «;» или переводом строки, каждый шаг —
// «[имя:] команда». Имя определяется по двоеточию без пробелов до него
// («Build: go build ./...»); пустое имя → «Step N».
func ParseCISteps(input string) []CIStep {
	parts := strings.FieldsFunc(input, func(r rune) bool {
		return r == ';' || r == '\n'
	})

	var steps []CIStep
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}

		name, run := "", part
		if idx := strings.Index(part, ":"); idx > 0 && !strings.Contains(part[:idx], " ") {
			name = strings.TrimSpace(part[:idx])
			run = strings.TrimSpace(part[idx+1:])
		}
		if run == "" {
			continue
		}
		steps = append(steps, CIStep{Name: name, Run: run})
	}

	for i := range steps {
		if steps[i].Name == "" {
			steps[i].Name = fmt.Sprintf("Step %d", i+1)
		}
	}
	return steps
}

// --- YAML-scalar helpers ------------------------------------------------------

// yamlScalar экранирует скаляр: кавычки только когда нужны
// (минималистичный эмиттер без внешних зависимостей).
func yamlScalar(s string) string {
	if !yamlNeedsQuote(s) {
		return s
	}
	// Одинарные кавычки: внутренняя ' удваивается (правило YAML).
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// yamlNeedsQuote — нужны ли скаляру кавычки: пустой, с обрамляющими
// пробелами или содержащий спецсимволы YAML.
func yamlNeedsQuote(s string) bool {
	if s == "" || strings.TrimSpace(s) != s {
		return true
	}
	if strings.ContainsAny(s, ":#{}[]&*!|>'\"%@`,") || strings.Contains(s, "\n") {
		return true
	}
	if strings.HasPrefix(s, "- ") {
		return true
	}
	return false
}
