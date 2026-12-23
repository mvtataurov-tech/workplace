package tools

import (
	"context"
	"fmt"
	"strings"

	"github.com/mvtataurov-tech/workplace/internal/app/agent"
)

// FileSearchTool — поиск по содержимому файлов через grep (AGENT-06).
type FileSearchTool struct {
	RootDir string // корень проекта (рабочий каталог grep)
	Runner  ShellExecutor
}

// NewFileSearchTool создаёт инструмент поиска.
func NewFileSearchTool(rootDir string, runner ShellExecutor) *FileSearchTool {
	return &FileSearchTool{RootDir: rootDir, Runner: runner}
}

// Name — имя инструмента.
func (t *FileSearchTool) Name() string { return "file_search" }

// Description — описание для LLM.
func (t *FileSearchTool) Description() string {
	return "Поиск подстроки или регулярного выражения по содержимому файлов проекта " +
		"(grep -rn). Параметры: pattern — что искать; path — каталог поиска (по умолчанию .)."
}

// Parameters — JSON Schema аргументов.
func (t *FileSearchTool) Parameters() agent.Schema {
	return agent.Schema{
		Type: "object",
		Properties: map[string]*agent.Property{
			"pattern": {Type: "string", Description: "Подстрока или регулярное выражение"},
			"path":    {Type: "string", Description: "Каталог поиска от корня проекта (по умолчанию .)"},
		},
		Required: []string{"pattern"},
	}
}

// Execute выполняет grep -rn и возвращает совпадения.
func (t *FileSearchTool) Execute(ctx context.Context, args map[string]any) (*agent.ToolResult, error) {
	pattern, err := argString(args, "pattern")
	if err != nil {
		return nil, err
	}
	target := "."
	if s, e := argString(args, "path"); e == nil && strings.TrimSpace(s) != "" {
		target = s
	}
	if t.Runner == nil {
		return nil, fmt.Errorf("tools: file_search: ShellExecutor не задан")
	}

	cmd := fmt.Sprintf("grep -rn --color=never -e %s %s", shq(pattern), shq(target))
	res, err := t.Runner.Run(ctx, cmd, t.RootDir)
	if err != nil {
		return &agent.ToolResult{
			Output:  fmt.Sprintf("file_search: команда не выполнена: %v", err),
			IsError: true,
		}, nil
	}

	// grep exit code 1 — «совпадений нет», это не ошибка.
	if res.ExitCode == 1 {
		return &agent.ToolResult{
			Output:   "Совпадений не найдено.",
			Metadata: map[string]any{"exit_code": res.ExitCode},
		}, nil
	}

	output := strings.TrimSpace(res.Stdout)
	if output == "" {
		output = strings.TrimSpace(res.Stderr)
	}
	return &agent.ToolResult{
		Output:  output,
		IsError: res.ExitCode > 1,
		Metadata: map[string]any{
			"exit_code": res.ExitCode,
			"pattern":   pattern,
		},
	}, nil
}
