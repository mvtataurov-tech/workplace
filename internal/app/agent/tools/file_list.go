package tools

import (
	"context"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/mvtataurov-tech/workplace/internal/app/agent"
)

// maxListEntries — потолок выдачи, чтобы не раздувать контекст LLM.
const maxListEntries = 500

// FileListTool — список файлов каталога проекта (AGENT-05) через filepath.WalkDir.
// Скрытые каталоги, .git, node_modules и vendor пропускаются; pattern фильтрует
// имена файлов по glob.
type FileListTool struct {
	RootDir string // корень проекта
}

// NewFileListTool создаёт инструмент списка файлов.
func NewFileListTool(rootDir string) *FileListTool {
	return &FileListTool{RootDir: rootDir}
}

// Name — имя инструмента.
func (t *FileListTool) Name() string { return "file_list" }

// Description — описание для LLM.
func (t *FileListTool) Description() string {
	return "Рекурсивно перечисляет файлы каталога проекта. Параметры: dir — каталог " +
		"от корня (по умолчанию .); pattern — glob-фильтр имён файлов (например, *.go)."
}

// Parameters — JSON Schema аргументов.
func (t *FileListTool) Parameters() agent.Schema {
	return agent.Schema{
		Type: "object",
		Properties: map[string]*agent.Property{
			"dir":     {Type: "string", Description: "Каталог от корня проекта (по умолчанию .)"},
			"pattern": {Type: "string", Description: "Glob-фильтр имён файлов, например *.go"},
		},
	}
}

// Execute перечисляет файлы каталога.
func (t *FileListTool) Execute(ctx context.Context, args map[string]any) (*agent.ToolResult, error) {
	root := t.RootDir
	if root == "" {
		root = "."
	}
	dir := "."
	if s, err := argString(args, "dir"); err == nil && strings.TrimSpace(s) != "" {
		dir = s
	}
	pattern := ""
	if s, ok := args["pattern"].(string); ok {
		pattern = s
	}

	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("tools: корень %q: %w", root, err)
	}
	full, err := SafeJoin(root, dir)
	if err != nil {
		return &agent.ToolResult{Output: fmt.Sprintf("file_list: %v", err), IsError: true}, nil
	}

	var entries []string
	truncated := false
	err = filepath.WalkDir(full, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		rel, rerr := filepath.Rel(rootAbs, p)
		if rerr != nil {
			rel = d.Name()
		}
		if d.IsDir() {
			name := d.Name()
			if p != full && (strings.HasPrefix(name, ".") ||
				name == "node_modules" || name == "vendor") {
				return fs.SkipDir
			}
			return nil
		}
		if pattern != "" {
			matched, merr := filepath.Match(pattern, d.Name())
			if merr != nil {
				return merr
			}
			if !matched {
				return nil
			}
		}
		if len(entries) >= maxListEntries {
			truncated = true
			return fs.SkipAll
		}
		size := int64(0)
		if info, ierr := d.Info(); ierr == nil {
			size = info.Size()
		}
		entries = append(entries, fmt.Sprintf("%s (%d bytes)", rel, size))
		return nil
	})
	if err != nil {
		return &agent.ToolResult{
			Output:  fmt.Sprintf("file_list: не удалось перечислить %q: %v", dir, err),
			IsError: true,
		}, nil
	}

	output := strings.Join(entries, "\n")
	if output == "" {
		output = fmt.Sprintf("Каталог %s пуст.", dir)
	}
	if truncated {
		output += fmt.Sprintf("\n… показаны первые %d записей", maxListEntries)
	}
	return &agent.ToolResult{
		Output: output,
		Metadata: map[string]any{
			"dir":       dir,
			"count":     len(entries),
			"truncated": truncated,
		},
	}, nil
}
