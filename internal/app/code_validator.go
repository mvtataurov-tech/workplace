package app

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/shell"
)

// StepStatus — итог одного шага проверки кода.
type StepStatus string

const (
	StepPassed  StepStatus = "passed"  // проверка пройдена
	StepFixed   StepStatus = "fixed"   // форматтер изменил файлы
	StepFailed  StepStatus = "failed"  // линтер нашёл проблемы
	StepSkipped StepStatus = "skipped" // инструмента нет или не выполнено условие
)

// StepResult — результат одного линтера или форматтера.
type StepResult struct {
	Name    string     // название шага («go vet»)
	Command string     // выполненная команда (пусто, если шаг пропущен)
	Status  StepStatus // итог
	Output  string     // вывод инструмента или причина пропуска
}

// ValidationReport — результат проверки сгенерированного кода.
type ValidationReport struct {
	Language domain.Language
	Steps    []StepResult
}

// Failed сообщает, завершился ли хотя бы один шаг ошибкой.
func (r ValidationReport) Failed() bool {
	for _, s := range r.Steps {
		if s.Status == StepFailed {
			return true
		}
	}
	return false
}

// String форматирует отчёт для вывода пользователю.
func (r ValidationReport) String() string {
	if len(r.Steps) == 0 {
		return "проверка кода: шагов нет"
	}
	var b strings.Builder
	for _, s := range r.Steps {
		fmt.Fprintf(&b, "[%s] %s", s.Status, s.Name)
		if out := strings.TrimSpace(s.Output); out != "" {
			fmt.Fprintf(&b, ": %s", out)
		}
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// lintStep описывает один шаг: форматтер (Fix) или линтер.
type lintStep struct {
	Name  string
	Tool  string   // исполняемый файл
	Args  []string // аргументы; элемент «{files}» заменяется списком файлов
	Fix   bool     // шаг переписывает файлы (форматтер)
	Needs string   // файл, который должен существовать в каталоге (go.mod)
}

// lintSteps возвращает шаги проверки языка: сначала форматтер, затем линтер.
// Для Java стандартного инструмента без настроенной сборки нет, поэтому
// список пуст (проверку обеспечивает сборка проекта).
func lintSteps(lang domain.Language) []lintStep {
	switch lang {
	case domain.Go:
		return []lintStep{
			{Name: "go fmt", Tool: "gofmt", Args: []string{"-l", "-w", "{files}"}, Fix: true},
			{Name: "go vet", Tool: "go", Args: []string{"vet", "./..."}, Needs: "go.mod"},
		}
	case domain.Python:
		return []lintStep{
			{Name: "black", Tool: "black", Args: []string{"--quiet", "{files}"}, Fix: true},
			{Name: "flake8", Tool: "flake8", Args: []string{"{files}"}},
		}
	case domain.JavaScript, domain.TypeScript:
		return []lintStep{
			{Name: "prettier", Tool: "prettier", Args: []string{"--write", "{files}"}, Fix: true},
			{Name: "eslint", Tool: "eslint", Args: []string{"{files}"}},
		}
	case domain.Rust:
		return []lintStep{
			{Name: "rustfmt", Tool: "rustfmt", Args: []string{"--edition", "2021", "{files}"}, Fix: true},
			{Name: "cargo clippy", Tool: "cargo", Args: []string{"clippy", "--quiet", "--", "-D", "warnings"}, Needs: "Cargo.toml"},
		}
	}
	return nil
}

// shellRunner — необходимый валидатору метод Shell Runner.
type shellRunner interface {
	Run(ctx context.Context, command, workDir string) (*shell.ShellResult, error)
}

// CodeValidator запускает форматтеры и линтеры языка над файлами.
type CodeValidator struct {
	runner   shellRunner
	lookPath func(string) (string, error) // поиск инструмента (подменяется в тестах)
}

// NewCodeValidator создаёт валидатор. Если runner == nil, команды
// выполняются настоящим Shell Runner с таймаутом 2 минуты.
func NewCodeValidator(runner shellRunner) *CodeValidator {
	if runner == nil {
		runner = shell.NewShellRunner(shell.WithTimeout(2 * time.Minute))
	}
	return &CodeValidator{runner: runner, lookPath: exec.LookPath}
}

// Validate выполняет шаги проверки языка lang в каталоге dir.
// files — пути (относительно dir) сгенерированных файлов; проверяются
// только файлы с расширениями языка. Отсутствующий инструмент даёт
// шаг skipped, а не ошибку: линтеры не обязаны стоять у каждого.
func (v *CodeValidator) Validate(ctx context.Context, lang domain.Language, dir string, files []string) ValidationReport {
	report := ValidationReport{Language: lang}

	var own []string
	for _, f := range files {
		if l, ok := domain.LanguageByFilename(f); ok && sameToolchain(l, lang) {
			own = append(own, f)
		}
	}

	for _, step := range lintSteps(lang) {
		report.Steps = append(report.Steps, v.runStep(ctx, step, dir, own))
	}
	return report
}

// sameToolchain: JavaScript и TypeScript проверяются одним набором инструментов.
func sameToolchain(a, b domain.Language) bool {
	js := func(l domain.Language) bool { return l == domain.JavaScript || l == domain.TypeScript }
	return a == b || (js(a) && js(b))
}

func (v *CodeValidator) runStep(ctx context.Context, step lintStep, dir string, files []string) StepResult {
	res := StepResult{Name: step.Name}

	usesFiles := false
	for _, a := range step.Args {
		if a == "{files}" {
			usesFiles = true
		}
	}
	if usesFiles && len(files) == 0 {
		res.Status, res.Output = StepSkipped, "нет файлов этого языка"
		return res
	}
	if step.Needs != "" {
		if _, err := os.Stat(filepath.Join(dir, step.Needs)); err != nil {
			res.Status, res.Output = StepSkipped, "нет файла "+step.Needs+" в "+dir
			return res
		}
	}
	tool, ok := v.resolveTool(step.Tool, dir)
	if !ok {
		res.Status, res.Output = StepSkipped, "инструмент "+step.Tool+" не найден"
		return res
	}

	parts := []string{quoteArg(tool)}
	for _, a := range step.Args {
		if a == "{files}" {
			for _, f := range files {
				parts = append(parts, quoteArg(f))
			}
			continue
		}
		parts = append(parts, quoteArg(a))
	}
	res.Command = strings.Join(parts, " ")

	result, err := v.runner.Run(ctx, res.Command, dir)
	if result != nil {
		res.Output = strings.TrimSpace(strings.TrimSpace(result.Stdout) + "\n" + strings.TrimSpace(result.Stderr))
	}
	switch {
	case err == nil && step.Fix && res.Output != "":
		res.Status = StepFixed // gofmt -l -w печатает изменённые файлы
	case err == nil:
		res.Status = StepPassed
	case shell.IsCommandNotFound(err):
		res.Status, res.Output = StepSkipped, "инструмент "+step.Tool+" не найден"
	default:
		res.Status = StepFailed
		if res.Output == "" {
			res.Output = err.Error()
		}
	}
	return res
}

// resolveTool ищет инструмент в PATH, затем в node_modules/.bin проекта.
func (v *CodeValidator) resolveTool(tool, dir string) (string, bool) {
	if p, err := v.lookPath(tool); err == nil {
		return p, true
	}
	local := filepath.Join(dir, "node_modules", ".bin", tool)
	if runtime.GOOS == "windows" {
		local += ".cmd"
	}
	if st, err := os.Stat(local); err == nil && !st.IsDir() {
		if abs, err := filepath.Abs(local); err == nil {
			return abs, true
		}
		return local, true
	}
	return "", false
}

// quoteArg экранирует аргумент для sh (на Windows — для cmd).
func quoteArg(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
			strings.ContainsRune("-_./:=@%+,\\", r))
	}) < 0 {
		return s
	}
	if runtime.GOOS == "windows" {
		return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"`
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
