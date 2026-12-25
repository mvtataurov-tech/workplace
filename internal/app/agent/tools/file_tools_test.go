// file_tools_test.go — исчерпывающие table-driven тесты файловых инструментов
// агента (file_read, file_write, file_list, file_search): все ветки Execute,
// граничные условия аргументов и FS-ошибки.
//
// Замечания по изоляции:
//   - FS — только t.TempDir(), per-test setup; порядок запуска не важен.
//   - TestFileList_EmptyRootAndBrokenCwd использует os.Chdir (глобальное
//     состояние), поэтому в файле нет t.Parallel(), а исходный cwd
//     восстанавливается через t.Cleanup.
//
// Documented gaps branch coverage на реальном FS (без рефакторинга):
//   - file_list.go: ошибка filepath.Rel внутри колбэка WalkDir и ошибка
//     d.Info() — недостижимы на Linux/macOS (Rel падает только между томами
//     Windows; DirEntry от os.WalkDir всегда имеет валидный Info).
//   - helpers.go SafeJoin: аналогично filepath.Rel.
package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/app/agent"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/shell"
)

// --- Мок ShellExecutor (testify/mock) ---------------------------------------

// MockShellExecutor — мок интерфейса ShellExecutor для file_search:
// позволяет задать ожидания Run и проверить их через AssertExpectations.
type MockShellExecutor struct{ mock.Mock }

var _ ShellExecutor = (*MockShellExecutor)(nil)

func (m *MockShellExecutor) Run(ctx context.Context, command, workDir string) (*shell.ShellResult, error) {
	args := m.Called(ctx, command, workDir)
	res, _ := args.Get(0).(*shell.ShellResult)
	return res, args.Error(1)
}

// --- Метаданные инструментов (Name/Description/Parameters) -------------------

func TestFileTools_Metadata(t *testing.T) {
	dir := t.TempDir()

	tests := []struct {
		name             string
		tool             agent.Tool
		wantName         string
		wantDescContains string
		wantRequired     []string
	}{
		{
			name: "file_read", tool: NewFileReadTool(dir), wantName: "file_read",
			wantDescContains: "Читает текстовый файл", wantRequired: []string{"path"},
		},
		{
			name: "file_write", tool: NewFileWriteTool(dir), wantName: "file_write",
			wantDescContains: "Записывает", wantRequired: []string{"path", "content"},
		},
		{
			name: "file_list", tool: NewFileListTool(dir), wantName: "file_list",
			wantDescContains: "перечисляет файлы", wantRequired: nil,
		},
		{
			name: "file_search", tool: NewFileSearchTool(dir, nil), wantName: "file_search",
			wantDescContains: "grep -rn", wantRequired: []string{"pattern"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.wantName, tt.tool.Name())
			require.Contains(t, tt.tool.Description(), tt.wantDescContains)

			schema := tt.tool.Parameters()
			require.Equal(t, "object", schema.Type)
			require.NotEmpty(t, schema.Properties)
			if len(tt.wantRequired) == 0 {
				require.Empty(t, schema.Required)
			} else {
				require.ElementsMatch(t, tt.wantRequired, schema.Required)
			}
		})
	}
}

// --- file_read (AGENT-03) ------------------------------------------------------

func TestFileRead_Execute(t *testing.T) {
	const baseContent = "l1\nl2\nl3"

	// Общие проверки полного чтения (используются в нескольких кейсах).
	assertFullRead := func(t *testing.T, res *agent.ToolResult) {
		t.Helper()
		require.False(t, res.IsError)
		require.Equal(t, baseContent, res.Output)
		require.Equal(t, 3, res.Metadata["lines_total"])
		require.Equal(t, 3, res.Metadata["lines_returned"])
		require.Equal(t, false, res.Metadata["truncated_bytes"])
	}

	tests := []struct {
		name       string
		content    string // содержимое a.txt; пусто → baseContent
		maxBytes   int64
		args       map[string]any
		wantGoErr  bool
		assertions func(t *testing.T, res *agent.ToolResult)
	}{
		{
			name:    "happy path: полное чтение (MaxBytes=0 → default 100KB)",
			args:    map[string]any{"path": "a.txt"},
			assertions: assertFullRead,
		},
		{
			name:       "граничное: отрицательный MaxBytes → тоже default",
			maxBytes:   -1,
			args:       map[string]any{"path": "a.txt"},
			assertions: assertFullRead,
		},
		{
			name:    "диапазон offset/limit",
			args:    map[string]any{"path": "a.txt", "offset": float64(1), "limit": float64(1)},
			assertions: func(t *testing.T, res *agent.ToolResult) {
				require.Equal(t, "l2", res.Output)
				require.Equal(t, 1, res.Metadata["lines_returned"])
			},
		},
		{
			name:    "limit не обрезает (offset+limit >= totalLines) — ветка false в switch",
			args:    map[string]any{"path": "a.txt", "offset": float64(1), "limit": float64(5)},
			assertions: func(t *testing.T, res *agent.ToolResult) {
				require.Equal(t, "l2\nl3", res.Output)
				require.Equal(t, 2, res.Metadata["lines_returned"])
			},
		},
		{
			name:    "offset за пределами файла → clamp (ветка offset >= totalLines)",
			args:    map[string]any{"path": "a.txt", "offset": float64(10)},
			assertions: func(t *testing.T, res *agent.ToolResult) {
				require.False(t, res.IsError)
				require.Equal(t, "", res.Output)
				require.Equal(t, 0, res.Metadata["lines_returned"])
				require.Equal(t, 3, res.Metadata["lines_total"])
			},
		},
		{
			name: "нулевой/отрицательный offset и limit игнорируются (тип int в argInt)",
			args: map[string]any{"path": "a.txt", "offset": -3, "limit": 0},
			assertions: func(t *testing.T, res *agent.ToolResult) {
				assertFullRead(t, res)
			},
		},
		{
			name:    "offset типа json.Number (валидный)",
			args:    map[string]any{"path": "a.txt", "offset": json.Number("2")},
			assertions: func(t *testing.T, res *agent.ToolResult) {
				require.Equal(t, "l3", res.Output)
			},
		},
		{
			name:    "offset типа json.Number (невалидный) → игнорируется",
			args:    map[string]any{"path": "a.txt", "offset": json.Number("abc")},
			assertions: func(t *testing.T, res *agent.ToolResult) {
				assertFullRead(t, res)
			},
		},
		{
			name:     "усечение по MaxBytes → truncated_bytes=true",
			content:  "0123456789",
			maxBytes: 4,
			args:     map[string]any{"path": "a.txt"},
			assertions: func(t *testing.T, res *agent.ToolResult) {
				require.Equal(t, "0123", res.Output)
				require.Equal(t, true, res.Metadata["truncated_bytes"])
			},
		},
		{
			name:    "файл не найден → предметная ошибка в ToolResult",
			args:    map[string]any{"path": "missing.txt"},
			assertions: func(t *testing.T, res *agent.ToolResult) {
				require.True(t, res.IsError)
				require.Contains(t, res.Output, "не удалось прочитать")
				require.Nil(t, res.Metadata)
			},
		},
		{
			name:    "path traversal → ошибка SafeJoin",
			args:    map[string]any{"path": "../outside.txt"},
			assertions: func(t *testing.T, res *agent.ToolResult) {
				require.True(t, res.IsError)
				require.Contains(t, res.Output, "file_read:")
				require.Contains(t, res.Output, "за пределы")
			},
		},
		{
			name:      "отсутствует аргумент path → Go-ошибка",
			args:      map[string]any{},
			wantGoErr: true,
		},
		{
			name:      "path не строка → Go-ошибка",
			args:      map[string]any{"path": 42},
			wantGoErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			content := tt.content
			if content == "" {
				content = baseContent
			}
			dir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte(content), 0o644))

			tool := NewFileReadTool(dir)
			tool.MaxBytes = tt.maxBytes

			res, err := tool.Execute(context.Background(), tt.args)

			if tt.wantGoErr {
				require.Error(t, err)
				require.Nil(t, res)
				return
			}
			require.NoError(t, err)
			tt.assertions(t, res)
		})
	}
}

// --- file_write (AGENT-04) ------------------------------------------------------

func TestFileWrite_Execute(t *testing.T) {
	tests := []struct {
		name       string
		args       map[string]any
		setup      func(t *testing.T, dir string)
		wantGoErr  bool
		assertions func(t *testing.T, res *agent.ToolResult, dir string)
	}{
		{
			name: "happy path: запись с созданием вложенных каталогов",
			args: map[string]any{"path": "out/nested/x.txt", "content": "hello"},
			assertions: func(t *testing.T, res *agent.ToolResult, dir string) {
				require.False(t, res.IsError)
				data, rerr := os.ReadFile(filepath.Join(dir, "out", "nested", "x.txt"))
				require.NoError(t, rerr)
				require.Equal(t, "hello", string(data))
				require.Equal(t, 5, res.Metadata["bytes"])
				require.Contains(t, res.Output, "записан")
			},
		},
		{
			name: "перезапись существующего файла",
			args: map[string]any{"path": "x.txt", "content": "new"},
			setup: func(t *testing.T, dir string) {
				require.NoError(t, os.WriteFile(filepath.Join(dir, "x.txt"), []byte("old"), 0o644))
			},
			assertions: func(t *testing.T, res *agent.ToolResult, dir string) {
				data, rerr := os.ReadFile(filepath.Join(dir, "x.txt"))
				require.NoError(t, rerr)
				require.Equal(t, "new", string(data))
			},
		},
		{
			name: "граничное: пустое содержимое → 0 байт",
			args: map[string]any{"path": "empty.txt", "content": ""},
			assertions: func(t *testing.T, res *agent.ToolResult, dir string) {
				require.False(t, res.IsError)
				data, rerr := os.ReadFile(filepath.Join(dir, "empty.txt"))
				require.NoError(t, rerr)
				require.Empty(t, data)
				require.Equal(t, 0, res.Metadata["bytes"])
			},
		},
		{
			name: "граничное: специальные символы и unicode",
			args: map[string]any{"path": "special.txt", "content": "таб\tкавычка \" и кавычка ' + юникод \"я\"\n"},
			assertions: func(t *testing.T, res *agent.ToolResult, dir string) {
				data, rerr := os.ReadFile(filepath.Join(dir, "special.txt"))
				require.NoError(t, rerr)
				require.Equal(t, "таб\tкавычка \" и кавычка ' + юникод \"я\"\n", string(data))
			},
		},
		{
			name:      "отсутствует path → Go-ошибка",
			args:      map[string]any{"content": "x"},
			wantGoErr: true,
		},
		{
			name:      "path не строка → Go-ошибка",
			args:      map[string]any{"path": 42, "content": "x"},
			wantGoErr: true,
		},
		{
			name:      "отсутствует content → Go-ошибка",
			args:      map[string]any{"path": "x.txt"},
			wantGoErr: true,
		},
		{
			name:      "content не строка → Go-ошибка",
			args:      map[string]any{"path": "x.txt", "content": 42},
			wantGoErr: true,
		},
		{
			name: "path traversal → ошибка SafeJoin, файл вне корня не создан",
			args: map[string]any{"path": "../secret.txt", "content": "evil"},
			assertions: func(t *testing.T, res *agent.ToolResult, dir string) {
				require.True(t, res.IsError)
				require.Contains(t, res.Output, "file_write:")
				_, rerr := os.ReadFile(filepath.Join(dir, "..", "secret.txt"))
				require.Error(t, rerr) // вне корня ничего не записано
			},
		},
		{
			// filepath.Dir(full) указывает на существующий ФАЙЛ → MkdirAll падает (ENOTDIR).
			name: "ошибка создания каталогов (путь проходит через файл)",
			args: map[string]any{"path": "blocker.txt/x.txt", "content": "x"},
			setup: func(t *testing.T, dir string) {
				require.NoError(t, os.WriteFile(filepath.Join(dir, "blocker.txt"), []byte("i am a file"), 0o644))
			},
			assertions: func(t *testing.T, res *agent.ToolResult, dir string) {
				require.True(t, res.IsError)
				require.Contains(t, res.Output, "не удалось создать каталоги")
			},
		},
		{
			// Целевой путь — существующий КАТАЛОГ → WriteFile падает (EISDIR).
			name: "ошибка записи (целевой путь — каталог)",
			args: map[string]any{"path": "d", "content": "x"},
			setup: func(t *testing.T, dir string) {
				require.NoError(t, os.MkdirAll(filepath.Join(dir, "d"), 0o755))
			},
			assertions: func(t *testing.T, res *agent.ToolResult, dir string) {
				require.True(t, res.IsError)
				require.Contains(t, res.Output, "не удалось записать")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			if tt.setup != nil {
				tt.setup(t, dir)
			}
			tool := NewFileWriteTool(dir)

			res, err := tool.Execute(context.Background(), tt.args)

			if tt.wantGoErr {
				require.Error(t, err)
				require.Nil(t, res)
				return
			}
			require.NoError(t, err)
			tt.assertions(t, res, dir)
		})
	}
}

// --- file_list (AGENT-05) ---------------------------------------------------------

func TestFileList_Execute(t *testing.T) {
	defaultSetup := func(t *testing.T, dir string) {
		t.Helper()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a"), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "b.md"), []byte("# b"), 0o644))
	}

	tests := []struct {
		name       string
		args       map[string]any
		setup      func(t *testing.T, dir string)
		wantGoErr  bool
		assertions func(t *testing.T, res *agent.ToolResult)
	}{
		{
			name: "happy path + пропуск .git/node_modules/vendor/скрытых каталогов",
			setup: func(t *testing.T, dir string) {
				defaultSetup(t, dir)
				for _, d := range []string{".git", "node_modules", "vendor", ".hidden"} {
					require.NoError(t, os.MkdirAll(filepath.Join(dir, d), 0o755))
					require.NoError(t, os.WriteFile(filepath.Join(dir, d, "inner.txt"), []byte("x"), 0o644))
				}
			},
			args: map[string]any{},
			assertions: func(t *testing.T, res *agent.ToolResult) {
				require.False(t, res.IsError)
				require.Contains(t, res.Output, "a.go")
				require.Contains(t, res.Output, "b.md")
				require.NotContains(t, res.Output, ".git")
				require.NotContains(t, res.Output, "node_modules")
				require.NotContains(t, res.Output, "vendor")
				require.NotContains(t, res.Output, ".hidden")
				require.Equal(t, 2, res.Metadata["count"])
				require.Equal(t, false, res.Metadata["truncated"])
			},
		},
		{
			name: "glob-фильтр по имени файла",
			setup: defaultSetup,
			args: map[string]any{"pattern": "*.go"},
			assertions: func(t *testing.T, res *agent.ToolResult) {
				require.Contains(t, res.Output, "a.go")
				require.NotContains(t, res.Output, "b.md")
				require.Equal(t, 1, res.Metadata["count"])
			},
		},
		{
			name:      "битый glob-паттерн → ошибка filepath.Match",
			setup:     defaultSetup,
			args:      map[string]any{"pattern": "["}, // незакрытый символьный класс
			assertions: func(t *testing.T, res *agent.ToolResult) {
				require.True(t, res.IsError)
				require.Contains(t, res.Output, "не удалось перечислить")
			},
		},
		{
			name: "pattern не строка → игнорируется",
			setup: defaultSetup,
			args: map[string]any{"pattern": 42},
			assertions: func(t *testing.T, res *agent.ToolResult) {
				require.Equal(t, 2, res.Metadata["count"])
			},
		},
		{
			name: "пустой каталог → сообщение 'Каталог %s пуст.'",
			setup: func(t *testing.T, dir string) {
				require.NoError(t, os.MkdirAll(filepath.Join(dir, "empty"), 0o755))
			},
			args: map[string]any{"dir": "empty"},
			assertions: func(t *testing.T, res *agent.ToolResult) {
				require.False(t, res.IsError)
				require.Equal(t, "Каталог empty пуст.", res.Output)
				require.Equal(t, 0, res.Metadata["count"])
			},
		},
		{
			name:      "несуществующий каталог → ошибка WalkDir",
			setup:     defaultSetup,
			args:      map[string]any{"dir": "nope"},
			assertions: func(t *testing.T, res *agent.ToolResult) {
				require.True(t, res.IsError)
				require.Contains(t, res.Output, "не удалось перечислить")
			},
		},
		{
			name:       "dir с path traversal → ошибка SafeJoin",
			setup:      defaultSetup,
			args:       map[string]any{"dir": "../../etc"},
			assertions: func(t *testing.T, res *agent.ToolResult) {
				require.True(t, res.IsError)
				require.Contains(t, res.Output, "file_list:")
				require.Contains(t, res.Output, "за пределы")
			},
		},
		{
			name:       "dir из одних пробелов → используется корень (ветка TrimSpace)",
			setup:      defaultSetup,
			args:       map[string]any{"dir": "   "},
			assertions: func(t *testing.T, res *agent.ToolResult) {
				require.False(t, res.IsError)
				require.Equal(t, 2, res.Metadata["count"])
			},
		},
		{
			name: "лимит maxListEntries → truncated + SkipAll",
			setup: func(t *testing.T, dir string) {
				for i := 0; i <= maxListEntries; i++ { // 501 файл: срабатывает на 501-м
					require.NoError(t,
						os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%03d.txt", i)), []byte("x"), 0o644))
				}
			},
			args: map[string]any{},
			assertions: func(t *testing.T, res *agent.ToolResult) {
				require.False(t, res.IsError)
				require.Equal(t, maxListEntries, res.Metadata["count"])
				require.Equal(t, true, res.Metadata["truncated"])
				require.Contains(t, res.Output, fmt.Sprintf("показаны первые %d записей", maxListEntries))
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			if tt.setup != nil {
				tt.setup(t, dir)
			} else {
				defaultSetup(t, dir)
			}
			tool := NewFileListTool(dir)

			res, err := tool.Execute(context.Background(), tt.args)

			if tt.wantGoErr {
				require.Error(t, err)
				require.Nil(t, res)
				return
			}
			require.NoError(t, err)
			tt.assertions(t, res)
		})
	}
}

// TestFileList_EmptyRootAndBrokenCwd покрывает две ветки, недостижимые без
// изменения глобального состояния процесса:
//  1. RootDir == "" → root = "." (текущий каталог);
//  2. ошибка filepath.Abs/os.Getwd — когда cwd удалён во время выполнения.
//
// Использует os.Chdir, поэтому несовместим с t.Parallel(); на Windows
// пропускается со skip (удалённый cwd держит handle).
func TestFileList_EmptyRootAndBrokenCwd(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("chdir+remove cwd: ненадёжно на Windows")
	}

	origDir, err := os.Getwd()
	require.NoError(t, err)
	// LIFO: этот cleanup выполнится ДО cleanup'а t.TempDir() и вернёт cwd.
	t.Cleanup(func() { _ = os.Chdir(origDir) })

	cwd := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "here.txt"), []byte("x"), 0o644))
	require.NoError(t, os.Chdir(cwd))

	// Ветка RootDir == "": перечисляем текущий каталог.
	tool := NewFileListTool("")
	res, err := tool.Execute(context.Background(), map[string]any{})
	require.NoError(t, err)
	require.Contains(t, res.Output, "here.txt")

	// Удаляем cwd → filepath.Abs(".") падает на os.Getwd().
	require.NoError(t, os.RemoveAll(cwd))

	_, err = tool.Execute(context.Background(), map[string]any{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "tools: корень")

	// Побочное покрытие: та же ошибка Abs внутри SafeJoin (helpers.go) —
	// FileReadTool с пустым RootDir.
	readTool := NewFileReadTool("")
	res, err = readTool.Execute(context.Background(), map[string]any{"path": "a.txt"})
	require.NoError(t, err)
	require.True(t, res.IsError)
	assert.Contains(t, res.Output, "tools: корень")
}

// --- file_search (AGENT-06) ---------------------------------------------------------

func TestFileSearch_Execute(t *testing.T) {
	tests := []struct {
		name      string
		runnerNil bool // Runner == nil в конструкторе
		args      map[string]any
		callRun   bool            // Execute должен вызвать Runner.Run
		result    *shell.ShellResult // результат Run (если callRun)
		runErr    error               // ошибка Run (если callRun)
		wantGoErr bool
		assertions func(t *testing.T, res *agent.ToolResult, gotCmd, gotWorkDir string)
	}{
		{
			name:    "happy path: совпадения найдены",
			args:    map[string]any{"pattern": "func Run"},
			callRun: true,
			result:  &shell.ShellResult{Stdout: "main.go:10:func Run()\n", ExitCode: 0},
			assertions: func(t *testing.T, res *agent.ToolResult, gotCmd, gotWorkDir string) {
				require.False(t, res.IsError)
				require.Contains(t, res.Output, "main.go:10")
				// Команда собрана через grep -rn с POSIX-экранированием.
				require.Equal(t, "grep -rn --color=never -e 'func Run' '.'", gotCmd)
				require.NotEmpty(t, gotWorkDir)
				require.Equal(t, "func Run", res.Metadata["pattern"])
			},
		},
		{
			name:    "явный путь поиска",
			args:    map[string]any{"pattern": "foo", "path": "src"},
			callRun: true,
			result:  &shell.ShellResult{Stdout: "src/a.go:1:foo\n", ExitCode: 0},
			assertions: func(t *testing.T, res *agent.ToolResult, gotCmd, _ string) {
				require.False(t, res.IsError)
				require.True(t, strings.HasSuffix(gotCmd, "'src'"))
			},
		},
		{
			name:    "path из одних пробелов → цель '.' (ветка TrimSpace)",
			args:    map[string]any{"pattern": "foo", "path": "   "},
			callRun: true,
			result:  &shell.ShellResult{Stdout: "a.go:1:foo\n", ExitCode: 0},
			assertions: func(t *testing.T, res *agent.ToolResult, gotCmd, _ string) {
				require.True(t, strings.HasSuffix(gotCmd, "'.'"))
			},
		},
		{
			name:    "экранирование одинарной кавычки в паттерне (shq)",
			args:    map[string]any{"pattern": "it's"},
			callRun: true,
			result:  &shell.ShellResult{Stdout: "a.go:1:it's\n", ExitCode: 0},
			assertions: func(t *testing.T, res *agent.ToolResult, gotCmd, _ string) {
				require.Contains(t, gotCmd, `'it'\''s'`)
			},
		},
		{
			name:    "exit code 1 → 'совпадений нет', не ошибка",
			args:    map[string]any{"pattern": "zzz"},
			callRun: true,
			result:  &shell.ShellResult{ExitCode: 1},
			assertions: func(t *testing.T, res *agent.ToolResult, _, _ string) {
				require.False(t, res.IsError)
				require.Equal(t, "Совпадений не найдено.", res.Output)
				require.Equal(t, 1, res.Metadata["exit_code"])
			},
		},
		{
			name:    "пустой stdout → fallback на stderr",
			args:    map[string]any{"pattern": "foo"},
			callRun: true,
			result:  &shell.ShellResult{Stdout: "   \n", Stderr: "grep: warning\n", ExitCode: 0},
			assertions: func(t *testing.T, res *agent.ToolResult, _, _ string) {
				require.False(t, res.IsError)
				require.Equal(t, "grep: warning", res.Output)
			},
		},
		{
			name:    "exit code > 1 → предметная ошибка",
			args:    map[string]any{"pattern": "foo"},
			callRun: true,
			result:  &shell.ShellResult{Stdout: "grep: boom\n", ExitCode: 2},
			assertions: func(t *testing.T, res *agent.ToolResult, _, _ string) {
				require.True(t, res.IsError)
				require.Equal(t, "grep: boom", res.Output)
				require.Equal(t, 2, res.Metadata["exit_code"])
			},
		},
		{
			name:    "Run вернул ошибку (context.DeadlineExceeded) → предметная ошибка",
			args:    map[string]any{"pattern": "foo"},
			callRun: true,
			runErr:  context.DeadlineExceeded,
			assertions: func(t *testing.T, res *agent.ToolResult, _, _ string) {
				require.True(t, res.IsError)
				require.Contains(t, res.Output, "команда не выполнена")
				require.Contains(t, res.Output, "context deadline exceeded")
			},
		},
		{
			name:    "Run вернул ошибку (context.Canceled) → предметная ошибка",
			args:    map[string]any{"pattern": "foo"},
			callRun: true,
			runErr:  context.Canceled,
			assertions: func(t *testing.T, res *agent.ToolResult, _, _ string) {
				require.True(t, res.IsError)
				require.Contains(t, res.Output, "context canceled")
			},
		},
		{
			name:      "отсутствует pattern → Go-ошибка (Run не вызывается)",
			args:      map[string]any{},
			wantGoErr: true,
		},
		{
			name:      "pattern не строка → Go-ошибка",
			args:      map[string]any{"pattern": 42},
			wantGoErr: true,
		},
		{
			name:      "Runner == nil → Go-ошибка",
			runnerNil: true,
			args:      map[string]any{"pattern": "foo"},
			wantGoErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()

			var gotCmd, gotWorkDir string
			m := new(MockShellExecutor)
			if tt.callRun {
				m.On("Run", mock.Anything, mock.Anything, mock.Anything).
					Run(func(args mock.Arguments) {
						gotCmd = args.String(1)
						gotWorkDir = args.String(2)
					}).
					Return(tt.result, tt.runErr)
			}

			var tool *FileSearchTool
			if tt.runnerNil {
				tool = NewFileSearchTool(dir, nil)
			} else {
				tool = NewFileSearchTool(dir, m)
			}

			res, err := tool.Execute(context.Background(), tt.args)

			if tt.wantGoErr {
				require.Error(t, err)
				require.Nil(t, res)
				return // ожиданий к моку не было — AssertExpectations не нужен
			}
			require.NoError(t, err)
			m.AssertExpectations(t)
			tt.assertions(t, res, gotCmd, gotWorkDir)
		})
	}
}
