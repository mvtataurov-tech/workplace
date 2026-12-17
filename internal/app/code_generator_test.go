package app

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// =====================================================================
// Мок LLM-клиента для генератора кода.
// =====================================================================

// mockCodeLLM — мок llm.LLMProvider: возвращает заготовленный ответ
// и запоминает сообщения последнего запроса.
type mockCodeLLM struct {
	response     string
	err          error
	lastMessages []llm.Message // журнал последнего запроса
}

func (m *mockCodeLLM) Chat(ctx context.Context, messages []llm.Message, opts llm.ChatOptions) (*llm.Response, error) {
	m.lastMessages = messages
	if m.err != nil {
		return nil, m.err
	}
	return &llm.Response{Content: m.response, Model: "mock-model"}, nil
}

func (m *mockCodeLLM) Stream(ctx context.Context, messages []llm.Message, opts llm.ChatOptions) (<-chan llm.StreamChunk, error) {
	ch := make(chan llm.StreamChunk, 2)
	go func() {
		defer close(ch)
		ch <- llm.StreamChunk{Content: m.response}
		ch <- llm.StreamChunk{Done: true}
	}()
	return ch, nil
}

// codeResponse — типичный ответ LLM с двумя именованными файлами.
const codeResponse = "Вот реализация:\n\n" +
	"```go\n// filename: main.go\npackage main\n\nfunc main() {}\n```\n\n" +
	"И хелперы:\n\n" +
	"```go\n// filename: utils/helper.go\npackage utils\n\nfunc Help() {}\n```\n"

// =====================================================================
// Тесты генерации.
// =====================================================================

func TestCodeGeneration(t *testing.T) {
	store := newStoryStore()
	mock := &mockCodeLLM{response: codeResponse}
	g := &mockGit{}

	outDir := t.TempDir()
	generator := NewCodeGenerator(mock, store, g)
	generator.SetOutputDir(outDir)

	err := generator.GenerateCode("story_001")
	require.NoError(t, err)

	// --- Файлы созданы на диске ---
	mainData, err := os.ReadFile(filepath.Join(outDir, "main.go"))
	require.NoError(t, err)
	assert.Contains(t, string(mainData), "func main()")
	// Директива filename не попала в тело файла.
	assert.NotContains(t, string(mainData), "// filename:")

	// Файл с поддиректорией — директория создана автоматически.
	helperData, err := os.ReadFile(filepath.Join(outDir, "utils", "helper.go"))
	require.NoError(t, err)
	assert.Contains(t, string(helperData), "package utils")

	// --- Git-коммит сделан ---
	require.Len(t, g.commits, 1)
	assert.Equal(t, "feat(story_001): generated code", g.commits[0])
	assert.ElementsMatch(t, []string{"main.go", "utils/helper.go"}, g.files[0])

	// --- Контекст содержал историю и инструкцию генерации ---
	require.NotEmpty(t, mock.lastMessages)
	assert.Equal(t, "system", mock.lastMessages[0].Role)
	last := mock.lastMessages[len(mock.lastMessages)-1]
	assert.Contains(t, last.Content, "Верни только код")
}

func TestGenerateCodeNoBlocks(t *testing.T) {
	store := newStoryStore()
	mock := &mockCodeLLM{response: "Просто текст без блоков кода."}
	g := &mockGit{}

	generator := NewCodeGenerator(mock, store, g)
	generator.SetOutputDir(t.TempDir())

	err := generator.GenerateCode("story_001")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "code block")
	assert.Empty(t, g.commits) // коммита не было
}

func TestGenerateCodeLLMError(t *testing.T) {
	store := newStoryStore()
	mock := &mockCodeLLM{err: context.DeadlineExceeded}
	g := &mockGit{}

	generator := NewCodeGenerator(mock, store, g)
	generator.SetOutputDir(t.TempDir())

	err := generator.GenerateCode("story_001")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "LLM")
}

func TestGenerateCodeStoryNotFound(t *testing.T) {
	generator := NewCodeGenerator(&mockCodeLLM{}, newStoryStore(), &mockGit{})

	err := generator.GenerateCode("missing")
	require.Error(t, err)
}

// =====================================================================
// Тесты парсинга code blocks.
// =====================================================================

func TestParseCodeBlocks(t *testing.T) {
	response := "Текст.\n\n```go\n// filename: a.go\npackage a\n```\n\n" +
		"Ещё:\n\n```\npackage b\n```\n"

	files, err := parseCodeBlocks(response)
	require.NoError(t, err)
	require.Len(t, files, 2)

	// Первый файл — имя из директивы.
	assert.Equal(t, "a.go", files[0].Filename)
	assert.Contains(t, files[0].Content, "package a")
	assert.NotContains(t, files[0].Content, "// filename:")

	// Второй блок без директивы — сгенерированное имя.
	assert.Equal(t, "generated_2.go", files[1].Filename)
	assert.Contains(t, files[1].Content, "package b")
}

func TestParseCodeBlocksEmpty(t *testing.T) {
	_, err := parseCodeBlocks("Обычный ответ без блоков.")
	require.Error(t, err)
}

// =====================================================================
// Тесты защиты от path traversal.
// =====================================================================

func TestSafeJoin(t *testing.T) {
	path, err := safeJoin("out", "utils/helper.go")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join("out", "utils", "helper.go"), path)

	// Выход из директории — ошибка.
	_, err = safeJoin("out", "../evil.go")
	assert.Error(t, err)

	// Абсолютный путь — ошибка.
	_, err = safeJoin("out", "/etc/passwd")
	assert.Error(t, err)
}
