package tools

import (
	"context"
	"fmt"
	"strings"

	"github.com/mvtataurov-tech/workplace/internal/app/agent"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/shell"
)

// gitRun выполняет «сырую» git-команду в каталоге проекта через ShellExecutor.
// Аргументы — внутренние константы или пути, экранированные shq: инъекция
// в командную строку невозможна (AGENT-SEC-01).
func gitRun(ctx context.Context, runner ShellExecutor, rootDir string, args ...string) (*shell.ShellResult, error) {
	return runner.Run(ctx, "git "+strings.Join(args, " "), rootDir)
}

// GitStatusTool — список изменённых файлов рабочего дерева (AGENT-GIT-01):
// git status --porcelain в каталоге проекта.
type GitStatusTool struct {
	RootDir string // корень (рабочий каталог) проекта
	Runner  ShellExecutor
}

// NewGitStatusTool создаёт инструмент git_status.
func NewGitStatusTool(rootDir string, runner ShellExecutor) *GitStatusTool {
	return &GitStatusTool{RootDir: rootDir, Runner: runner}
}

// Name — имя инструмента.
func (t *GitStatusTool) Name() string { return "git_status" }

// Description — описание для LLM.
func (t *GitStatusTool) Description() string {
	return "Возвращает список изменённых файлов git-репозитория проекта " +
		"(git status --porcelain): статусы и пути без кавычек."
}

// Parameters — JSON Schema аргументов (аргументов нет).
func (t *GitStatusTool) Parameters() agent.Schema {
	return agent.Schema{Type: "object"}
}

// Execute выполняет git status --porcelain.
func (t *GitStatusTool) Execute(ctx context.Context, args map[string]any) (*agent.ToolResult, error) {
	if t.Runner == nil {
		return nil, fmt.Errorf("tools: git_status: ShellExecutor не задан")
	}

	res, err := gitRun(ctx, t.Runner, t.RootDir, "status", "--porcelain")
	if err != nil {
		return &agent.ToolResult{
			Output:  fmt.Sprintf("git_status: команда не выполнена: %v", err),
			IsError: true,
		}, nil
	}
	if res.ExitCode != 0 {
		stderr := strings.TrimSpace(res.Stderr)
		if stderr == "" {
			stderr = fmt.Sprintf("код возврата %d", res.ExitCode)
		}
		return &agent.ToolResult{
			Output:  fmt.Sprintf("git_status: git status: %s", stderr),
			IsError: true,
		}, nil
	}

	var lines []string
	for _, line := range strings.Split(res.Stdout, "\n") {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		}
	}

	output := strings.Join(lines, "\n")
	if output == "" {
		output = "(рабочее дерево чистое)"
	}
	return &agent.ToolResult{
		Output:   output,
		Metadata: map[string]any{"changed": len(lines)},
	}, nil
}
