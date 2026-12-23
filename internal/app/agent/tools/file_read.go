package tools

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/mvtataurov-tech/workplace/internal/app/agent"
)

// defaultReadMaxBytes — лимит читаемого файла: 100 KB.
const defaultReadMaxBytes = 100 * 1024

// FileReadTool — чтение текстового файла из корня проекта (AGENT-03).
// Поддерживает offset/limit по строкам; файлы больше MaxBytes обрезаются
// с пометкой truncated_bytes.
type FileReadTool struct {
	RootDir  string // корень проекта
	MaxBytes int64  // лимит чтения; 0 → defaultReadMaxBytes (100 KB)
}

// NewFileReadTool создаёт инструмент чтения файла.
func NewFileReadTool(rootDir string) *FileReadTool {
	return &FileReadTool{RootDir: rootDir}
}

// Name — имя инструмента.
func (t *FileReadTool) Name() string { return "file_read" }

// Description — описание для LLM.
func (t *FileReadTool) Description() string {
	return "Читает текстовый файл проекта. Параметры: path — путь от корня проекта; " +
		"offset и limit — диапазон строк (необязательно)."
}

// Parameters — JSON Schema аргументов.
func (t *FileReadTool) Parameters() agent.Schema {
	return agent.Schema{
		Type: "object",
		Properties: map[string]*agent.Property{
			"path":   {Type: "string", Description: "Путь к файлу от корня проекта"},
			"offset": {Type: "integer", Description: "Номер первой строки, 0-based (необязательно)"},
			"limit":  {Type: "integer", Description: "Максимум строк в ответе (необязательно)"},
		},
		Required: []string{"path"},
	}
}

// Execute читает файл и возвращает его содержимое (при необходимости — срез строк).
func (t *FileReadTool) Execute(ctx context.Context, args map[string]any) (*agent.ToolResult, error) {
	path, err := argString(args, "path")
	if err != nil {
		return nil, err
	}
	full, err := SafeJoin(t.RootDir, path)
	if err != nil {
		return &agent.ToolResult{Output: fmt.Sprintf("file_read: %v", err), IsError: true}, nil
	}

	data, err := os.ReadFile(full)
	if err != nil {
		return &agent.ToolResult{
			Output:  fmt.Sprintf("file_read: не удалось прочитать %q: %v", path, err),
			IsError: true,
		}, nil
	}

	maxBytes := t.MaxBytes
	if maxBytes <= 0 {
		maxBytes = defaultReadMaxBytes
	}
	truncatedBytes := false
	if int64(len(data)) > maxBytes {
		data = data[:maxBytes]
		truncatedBytes = true
	}

	lines := strings.Split(string(data), "\n")
	totalLines := len(lines)

	offset := 0
	if v, ok := argInt(args, "offset"); ok && v > 0 {
		offset = v
	}
	limit := 0
	if v, ok := argInt(args, "limit"); ok && v > 0 {
		limit = v
	}

	end := totalLines
	switch {
	case offset >= totalLines:
		offset = totalLines
		end = totalLines
	case limit > 0 && offset+limit < end:
		end = offset + limit
	}
	selected := lines[offset:end]

	return &agent.ToolResult{
		Output: strings.Join(selected, "\n"),
		Metadata: map[string]any{
			"path":            path,
			"lines_returned":  len(selected),
			"lines_total":     totalLines,
			"truncated_bytes": truncatedBytes,
		},
	}, nil
}
