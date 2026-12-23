package tools

import (
	"context"
	"fmt"
	"strings"

	"github.com/mvtataurov-tech/workplace/internal/app/agent"
)

// Значения лимита git_log.
const (
	defaultGitLogN = 10
	maxGitLogN     = 100
)

// GitLogTool — последние N коммитов (AGENT-GIT-04): git log --oneline -n N.
type GitLogTool struct {
	RootDir string // корень (рабочий каталог) проекта
	Runner  ShellExecutor
}

// NewGitLogTool создаёт инструмент git_log.
func NewGitLogTool(rootDir string, runner ShellExecutor) *GitLogTool {
	return &GitLogTool{RootDir: rootDir, Runner: runner}
}

// Name — имя инструмента.
func (t *GitLogTool) Name() string { return "git_log" }

// Description — описание для LLM.
func (t *GitLogTool) Description() string {
	return "Возвращает последние N коммитов репозитория проекта в формате " +
		"git log --oneline. Параметры: n — количество коммитов (по умолчанию 10, максимум 100)."
}

// Parameters — JSON Schema аргументов.
func (t *GitLogTool) Parameters() agent.Schema {
	return agent.Schema{
		Type: "object",
		Properties: map[string]*agent.Property{
			"n": {Type: "integer", Description: "Количество коммитов (по умолчанию 10, максимум 100)"},
		},
	}
}

// Execute выполняет git log --oneline -n N.
func (t *GitLogTool) Execute(ctx context.Context, args map[string]any) (*agent.ToolResult, error) {
	if t.Runner == nil {
		return nil, fmt.Errorf("tools: git_log: ShellExecutor не задан")
	}

	n := defaultGitLogN
	if v, ok := argInt(args, "n"); ok && v > 0 {
		n = v
		if n > maxGitLogN {
			n = maxGitLogN
		}
	}

	res, err := gitRun(ctx, t.Runner, t.RootDir, "log", "--oneline", "-n", fmt.Sprintf("%d", n))
	if err != nil {
		return &agent.ToolResult{
			Output:  fmt.Sprintf("git_log: команда не выполнена: %v", err),
			IsError: true,
		}, nil
	}
	if res.ExitCode != 0 {
		stderr := strings.TrimSpace(res.Stderr)
		return &agent.ToolResult{
			Output:  fmt.Sprintf("git_log: git log: %s", stderr),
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
		output = "(коммитов нет)"
	}
	return &agent.ToolResult{
		Output:   output,
		Metadata: map[string]any{"commits": len(lines)},
	}, nil
}
