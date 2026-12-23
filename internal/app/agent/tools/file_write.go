package tools

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/mvtataurov-tech/workplace/internal/app/agent"
)

// FileWriteTool — запись файла в корень проекта (AGENT-04).
// Родительские каталоги создаются автоматически; защита от path traversal
// через SafeJoin.
type FileWriteTool struct {
	RootDir string // корень проекта
}

// NewFileWriteTool создаёт инструмент записи файла.
func NewFileWriteTool(rootDir string) *FileWriteTool {
	return &FileWriteTool{RootDir: rootDir}
}

// Name — имя инструмента.
func (t *FileWriteTool) Name() string { return "file_write" }

// Description — описание для LLM.
func (t *FileWriteTool) Description() string {
	return "Записывает (создаёт или перезаписывает) текстовый файл в проекте. " +
		"Параметры: path — путь от корня проекта, content — содержимое файла."
}

// Parameters — JSON Schema аргументов.
func (t *FileWriteTool) Parameters() agent.Schema {
	return agent.Schema{
		Type: "object",
		Properties: map[string]*agent.Property{
			"path":    {Type: "string", Description: "Путь к файлу от корня проекта"},
			"content": {Type: "string", Description: "Содержимое файла"},
		},
		Required: []string{"path", "content"},
	}
}

// Execute записывает файл, создавая родительские каталоги при необходимости.
func (t *FileWriteTool) Execute(ctx context.Context, args map[string]any) (*agent.ToolResult, error) {
	path, err := argString(args, "path")
	if err != nil {
		return nil, err
	}
	content, ok := args["content"].(string)
	if !ok {
		return nil, fmt.Errorf("tools: аргумент %q обязателен (строка)", "content")
	}

	full, err := SafeJoin(t.RootDir, path)
	if err != nil {
		return &agent.ToolResult{Output: fmt.Sprintf("file_write: %v", err), IsError: true}, nil
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return &agent.ToolResult{
			Output:  fmt.Sprintf("file_write: не удалось создать каталоги для %q: %v", path, err),
			IsError: true,
		}, nil
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		return &agent.ToolResult{
			Output:  fmt.Sprintf("file_write: не удалось записать %q: %v", path, err),
			IsError: true,
		}, nil
	}

	return &agent.ToolResult{
		Output: fmt.Sprintf("Файл %s записан (%d байт).", path, len(content)),
		Metadata: map[string]any{
			"path":  full,
			"bytes": len(content),
		},
	}, nil
}
