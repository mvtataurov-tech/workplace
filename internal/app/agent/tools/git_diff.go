package tools

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/mvtataurov-tech/workplace/internal/app/agent"
)

// DiffOutputLimit — лимит вывода git_diff: 100 КБ (как у shell_exec).
const DiffOutputLimit = 100 * 1024

// GitDiffTool — unified diff рабочего дерева (AGENT-GIT-02):
// git diff [-- <path>].
type GitDiffTool struct {
	RootDir string // корень (рабочий каталог) проекта
	Runner  ShellExecutor
}

// NewGitDiffTool создаёт инструмент git_diff.
func NewGitDiffTool(rootDir string, runner ShellExecutor) *GitDiffTool {
	return &GitDiffTool{RootDir: rootDir, Runner: runner}
}

// Name — имя инструмента.
func (t *GitDiffTool) Name() string { return "git_diff" }

// Description — описание для LLM.
func (t *GitDiffTool) Description() string {
	return "Возвращает unified diff незакоммиченных изменений git-репозитория. " +
		"Параметры: path — путь файла от корня проекта (необязательно; тогда diff только по нему)."
}

// Parameters — JSON Schema аргументов.
func (t *GitDiffTool) Parameters() agent.Schema {
	return agent.Schema{
		Type: "object",
		Properties: map[string]*agent.Property{
			"path": {Type: "string", Description: "Путь файла от корня проекта (необязательно)"},
		},
	}
}

// Execute выполняет git diff с необязательным фильтром по пути.
func (t *GitDiffTool) Execute(ctx context.Context, args map[string]any) (*agent.ToolResult, error) {
	if t.Runner == nil {
		return nil, fmt.Errorf("tools: git_diff: ShellExecutor не задан")
	}

	gitArgs := []string{"diff"}

	// Необязательный path: резолвится через SafeJoin (защита от path
	// traversal) и приводится к пути относительно корня проекта.
	if s, e := argString(args, "path"); e == nil && strings.TrimSpace(s) != "" {
		resolved, jerr := SafeJoin(t.RootDir, s)
		if jerr != nil {
			return &agent.ToolResult{
				Output:  fmt.Sprintf("git_diff: %v", jerr),
				IsError: true,
			}, nil
		}
		absRoot, aerr := filepath.Abs(t.RootDir)
		if aerr != nil {
			return &agent.ToolResult{
				Output:  fmt.Sprintf("git_diff: корень проекта %q: %v", t.RootDir, aerr),
				IsError: true,
			}, nil
		}
		rel, rerr := filepath.Rel(absRoot, resolved)
		if rerr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return &agent.ToolResult{
				Output:  fmt.Sprintf("git_diff: путь %q выходит за пределы корня проекта", s),
				IsError: true,
			}, nil
		}
		// «--» отделяет пути от опций, shq экранирует значение (AGENT-SEC-01).
		gitArgs = append(gitArgs, "--", shq(filepath.ToSlash(rel)))
	}

	res, err := gitRun(ctx, t.Runner, t.RootDir, gitArgs...)
	if err != nil {
		return &agent.ToolResult{
			Output:  fmt.Sprintf("git_diff: команда не выполнена: %v", err),
			IsError: true,
		}, nil
	}
	if res.ExitCode != 0 {
		stderr := strings.TrimSpace(res.Stderr)
		return &agent.ToolResult{
			Output:  fmt.Sprintf("git_diff: git diff: %s", stderr),
			IsError: true,
		}, nil
	}

	output, truncated := truncateText(strings.TrimRight(res.Stdout, "\n"), DiffOutputLimit)
	if output == "" {
		output = "(изменений нет)"
	}
	meta := map[string]any{"truncated": truncated}
	return &agent.ToolResult{Output: output, Metadata: meta}, nil
}
