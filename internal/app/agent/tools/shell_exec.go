package tools

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/mvtataurov-tech/workplace/internal/app/agent"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/shell"
)

// Значения таймаута shell_exec по умолчанию.
const (
	defaultShellTimeout = 60 * time.Second
	maxShellTimeout     = 10 * time.Minute
)

// ShellExecutor — узкий интерфейс выполнения shell-команд для инструментов.
// Удовлетворяется shell.ShellRunner (Run).
type ShellExecutor interface {
	Run(ctx context.Context, command, workDir string) (*shell.ShellResult, error)
}

// Проверка совместимости на этапе компиляции: *shell.Runner реализует интерфейс.
var _ interface {
	Run(ctx context.Context, command, workDir string) (*shell.ShellResult, error)
} = (ShellExecutor(nil)).Run

// ShellExecTool — выполнение shell-команд через существующий ShellRunner (AGENT-07).
type ShellExecTool struct {
	RootDir string // корень проекта (каталог по умолчанию и база для workdir)
	Runner  ShellExecutor
}

// NewShellExecTool создаёт инструмент выполнения команд.
func NewShellExecTool(rootDir string, runner ShellExecutor) *ShellExecTool {
	return &ShellExecTool{RootDir: rootDir, Runner: runner}
}

// Name — имя инструмента.
func (t *ShellExecTool) Name() string { return "shell_exec" }

// Description — описание для LLM.
func (t *ShellExecTool) Description() string {
	return "Выполняет shell-команду в каталоге проекта и возвращает stdout/stderr. " +
		"Параметры: command — команда; workdir — рабочий каталог (необязательно); " +
		"timeout — таймаут в секундах (по умолчанию 60)."
}

// Parameters — JSON Schema аргументов.
func (t *ShellExecTool) Parameters() agent.Schema {
	return agent.Schema{
		Type: "object",
		Properties: map[string]*agent.Property{
			"command": {Type: "string", Description: "Shell-команда для выполнения"},
			"workdir": {Type: "string", Description: "Рабочий каталог от корня проекта (необязательно)"},
			"timeout": {Type: "integer", Description: "Таймаут в секундах (по умолчанию 60, максимум 600)"},
		},
		Required: []string{"command"},
	}
}

// Execute выполняет команду с таймаутом через ShellRunner.
func (t *ShellExecTool) Execute(ctx context.Context, args map[string]any) (*agent.ToolResult, error) {
	command, err := argString(args, "command")
	if err != nil {
		return nil, err
	}
	if t.Runner == nil {
		return nil, fmt.Errorf("tools: shell_exec: ShellExecutor не задан")
	}

	timeout := defaultShellTimeout
	if v, ok := argInt(args, "timeout"); ok && v > 0 {
		timeout = time.Duration(v) * time.Second
		if timeout > maxShellTimeout {
			timeout = maxShellTimeout
		}
	}

	workDir := ""
	if s, e := argString(args, "workdir"); e == nil && strings.TrimSpace(s) != "" {
		resolved, jerr := SafeJoin(t.RootDir, s)
		if jerr != nil {
			return &agent.ToolResult{
				Output:  fmt.Sprintf("shell_exec: %v", jerr),
				IsError: true,
			}, nil
		}
		workDir = resolved
	}

	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	start := time.Now()
	res, err := t.Runner.Run(runCtx, command, workDir)
	if err != nil {
		return &agent.ToolResult{
			Output:  fmt.Sprintf("shell_exec: команда не выполнена: %v", err),
			IsError: true,
		}, nil
	}

	var sb strings.Builder
	sb.WriteString(strings.TrimSpace(res.Stdout))
	if stderr := strings.TrimSpace(res.Stderr); stderr != "" {
		if sb.Len() > 0 {
			sb.WriteString("\n")
		}
		sb.WriteString("[stderr]\n")
		sb.WriteString(stderr)
	}
	output := sb.String()
	if output == "" {
		output = "(пустой вывод)"
	}

	return &agent.ToolResult{
		Output:  output,
		IsError: res.ExitCode != 0,
		Metadata: map[string]any{
			"exit_code":   res.ExitCode,
			"duration_ms": time.Since(start).Milliseconds(),
		},
	}, nil
}
