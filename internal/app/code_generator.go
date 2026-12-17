package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// codeLLM — необходимый CodeGenerator метод LLM-клиента.
// llm.LLMClient его удовлетворяет структурно.
type codeLLM interface {
	Chat(ctx context.Context, messages []llm.Message, opts llm.ChatOptions) (*llm.Response, error)
}

// GeneratedFile — файл, извлечённый из ответа LLM.
type GeneratedFile struct {
	Filename string // имя файла (из директивы «// filename: X» или сгенерированное)
	Content  string // содержимое файла
}

// CodeGenerator генерирует код по истории: собирает контекст через
// ContextBuilder, запрашивает LLM, парсит code blocks из ответа,
// записывает файлы в проект и делает git-коммит.
type CodeGenerator struct {
	builder   *ContextBuilder
	llm       codeLLM
	git       gitCommitter
	outputDir string // директория для записи сгенерированных файлов
	model     string // модель LLM (пусто — из конфигурации клиента)
}

// NewCodeGenerator создаёт генератор кода. store используется
// и как хранилище артефактов, и как источник контекста.
func NewCodeGenerator(llmClient codeLLM, store contextSource, g gitCommitter) *CodeGenerator {
	return &CodeGenerator{
		builder:   NewContextBuilder(store),
		llm:       llmClient,
		git:       g,
		outputDir: ".",
	}
}

// SetOutputDir задаёт директорию для записи сгенерированных файлов.
func (g *CodeGenerator) SetOutputDir(dir string) {
	if dir != "" {
		g.outputDir = dir
	}
}

// SetSourceDir пробрасывает директорию исходного кода в ContextBuilder.
func (g *CodeGenerator) SetSourceDir(dir string) {
	g.builder.SetSourceDir(dir)
}

// SetMaxTokens задаёт лимит токенов контекста.
func (g *CodeGenerator) SetMaxTokens(n int) {
	g.builder.SetMaxTokens(n)
}

// SetModel задаёт модель LLM для генерации.
func (g *CodeGenerator) SetModel(model string) {
	g.model = model
}

// codeGenPrompt — инструкция генерации кода (финальное сообщение запроса).
const codeGenPrompt = "Ты - разработчик. Реализуй следующую историю.\n\n" +
	"Напиши код на Go. Верни только код в формате:\n\n" +
	"```go\n// filename: main.go\npackage main\n...\n```\n\n" +
	"Для каждого файла укажи имя в комментарии «// filename: <имя>» внутри блока кода."

// GenerateCode генерирует код для истории storyID:
// контекст → LLM → парсинг code blocks → запись файлов → git-коммит.
func (g *CodeGenerator) GenerateCode(storyID string) error {
	// 1. Контекст из артефактов проекта.
	messages, err := g.builder.BuildForStory(storyID)
	if err != nil {
		return err
	}

	// 2. Инструкция генерации — последним сообщением.
	messages = append(messages, llm.Message{Role: "user", Content: codeGenPrompt})

	// 3. Запрос к LLM.
	resp, err := g.llm.Chat(context.Background(), messages, llm.ChatOptions{Model: g.model})
	if err != nil {
		return fmt.Errorf("app: запрос кода к LLM: %w", err)
	}

	// 4. Парсинг code blocks из ответа.
	files, err := parseCodeBlocks(resp.Content)
	if err != nil {
		return err
	}

	// 5. Запись файлов в проект.
	paths := make([]string, 0, len(files))
	for _, f := range files {
		path, err := safeJoin(g.outputDir, f.Filename)
		if err != nil {
			return err
		}

		// Создаём поддиректории (например, utils/helper.go).
		if dir := filepath.Dir(path); dir != "." && dir != "" {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return fmt.Errorf("app: создание директории %q: %w", dir, err)
			}
		}

		if err := os.WriteFile(path, []byte(f.Content), 0o644); err != nil {
			return fmt.Errorf("app: запись файла %q: %w", path, err)
		}
		paths = append(paths, f.Filename)
	}

	// 6. Git-коммит сгенерированного кода.
	message := fmt.Sprintf("feat(%s): generated code", storyID)
	if err := g.git.Commit(message, paths); err != nil {
		return fmt.Errorf("app: git commit %q: %w", message, err)
	}
	return nil
}

// parseCodeBlocks извлекает файлы из fenced-блоков кода (```go ... ```).
// Имя файла каждого блока берётся из комментария «// filename: X»
// в первых строках блока; если директивы нет — generated_N.go.
func parseCodeBlocks(response string) ([]GeneratedFile, error) {
	var files []GeneratedFile

	lines := strings.Split(response, "\n")
	inBlock := false
	index := 0
	var current []string

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)

		switch {
		case !inBlock && (trimmed == "```go" || trimmed == "```"):
			// Начало блока кода.
			inBlock = true
			current = nil

		case inBlock && trimmed == "```":
			// Конец блока — сохраняем файл.
			inBlock = false
			index++
			f, err := toGeneratedFile(current, index)
			if err == nil {
				files = append(files, f)
			}

		case inBlock:
			current = append(current, line)
		}
	}

	if len(files) == 0 {
		return nil, fmt.Errorf("app: в ответе LLM не найдено ни одного code block")
	}
	return files, nil
}

// toGeneratedFile превращает строки блока в файл. Директива имени
// («// filename: X») ищется в первых трёх строках и удаляется из тела.
func toGeneratedFile(lines []string, index int) (GeneratedFile, error) {
	f := GeneratedFile{Filename: fmt.Sprintf("generated_%d.go", index)}

	body := lines
	for i, line := range lines {
		if i >= 3 {
			break // директива ищется только в первых строках
		}
		if name, ok := extractFilenameDirective(line); ok {
			f.Filename = name
			// Убираем строку с директивой из тела файла.
			body = append(append([]string{}, lines[:i]...), lines[i+1:]...)
			break
		}
	}

	content := strings.TrimSpace(strings.Join(body, "\n"))
	if content == "" {
		return f, fmt.Errorf("app: пустой code block #%d", index)
	}
	f.Content = content + "\n"

	return f, nil
}

// extractFilenameDirective ищет в строке директиву «// filename: X».
func extractFilenameDirective(line string) (string, bool) {
	trimmed := strings.TrimSpace(line)
	const prefix = "// filename:"
	if !strings.HasPrefix(strings.ToLower(trimmed), prefix) {
		return "", false
	}
	name := strings.TrimSpace(trimmed[len(prefix):])
	return name, name != ""
}

// safeJoin объединяет директорию и имя файла, защищая от path traversal
// в именах файлов, присланных LLM (абсолютные пути и «..» запрещены).
func safeJoin(dir, filename string) (string, error) {
	clean := filepath.Clean(strings.TrimSpace(filename))

	if clean == "" || clean == "." || filepath.IsAbs(clean) ||
		clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("app: небезопасное имя файла %q", filename)
	}
	return filepath.Join(dir, clean), nil
}
