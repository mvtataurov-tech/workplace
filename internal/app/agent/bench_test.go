// Бенчмарки AI-агента (AGENT-TEST-03): длительность ReAct-цикла,
// скорость выполнения инструментов, суммаризация памяти и сборка контекста.
//
// Целевые показатели:
//   - простая задача:            < 30 секунд
//   - сложная задача (10 шагов): < 2 минуты
//   - инструмент (без shell):    < 100 мс
//   - суммаризация истории:      < 5 секунд
//
// LLM — стуб в памяти (httptest не нужен), поэтому бенчмарки измеряют
// оверхед ядра, а не сеть. Запуск:
//
//	go test -run='^$' -bench=. -benchmem ./internal/app/agent/
package agent

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/mvtataurov-tech/workplace/internal/app/agent/memory"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// --- Стуб LLM -----------------------------------------------------------------

// benchLLM — стуб провайдера: ChatWithTools отдаёт предзаданный сценарий,
// Chat (служебные вызовы суммаризации) — фиксированное саммари. Удовлетворяет
// и LLMProvider, и memory.ChatModel.
type benchLLM struct {
	mu    sync.Mutex
	steps []llm.Response
	idx   int
}

var (
	_ LLMProvider      = (*benchLLM)(nil) // ChatWithTools — ReAct-цикл
	_ memory.ChatModel = (*benchLLM)(nil) // Chat — суммаризация и извлечение знаний
)

func (l *benchLLM) ChatWithTools(ctx context.Context, messages []llm.Message,
	toolsList []llm.Tool, opts llm.ChatOptions) (*llm.Response, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.idx >= len(l.steps) {
		return &llm.Response{Content: "Готово."}, nil
	}
	resp := l.steps[l.idx]
	l.idx++
	return &resp, nil
}

func (l *benchLLM) Chat(ctx context.Context, messages []llm.Message,
	opts llm.ChatOptions) (*llm.Response, error) {
	return &llm.Response{Content: "Саммари истории сессии."}, nil
}

// reset возвращает счётчик сценария в начало (новая итерация бенчмарка).
func (l *benchLLM) reset() {
	l.mu.Lock()
	l.idx = 0
	l.mu.Unlock()
}

// toolCallStep — шаг сценария: вызов инструмента name с аргументами args.
func toolCallStep(id, name string, args map[string]any) llm.Response {
	return llm.Response{
		Content: "",
		ToolCalls: []llm.ToolCall{{
			ID: id, Name: name, Arguments: args,
		}},
	}
}

// --- Стуб инструмента ----------------------------------------------------------

// benchTool — минимальный инструмент «записать файл» для бенчмарка
// выполнения инструментов (без зависимости от пакета tools во избежание
// import cycle в internal-тестах).
type benchTool struct{ dir string }

func (t *benchTool) Name() string { return "bench_write" }

func (t *benchTool) Description() string {
	return "Пишет файл: path — имя, content — содержимое."
}

func (t *benchTool) Parameters() Schema {
	return Schema{
		Type: "object",
		Properties: map[string]*Property{
			"path":    {Type: "string", Description: "Путь от корня"},
			"content": {Type: "string", Description: "Содержимое"},
		},
		Required: []string{"path", "content"},
	}
}

func (t *benchTool) Execute(ctx context.Context, args map[string]any) (*ToolResult, error) {
	path, _ := args["path"].(string)
	content, _ := args["content"].(string)
	if path == "" || content == "" {
		return &ToolResult{Output: "bench_write: нужны path и content", IsError: true}, nil
	}
	full := t.dir + string(os.PathSeparator) + path
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		return &ToolResult{Output: err.Error(), IsError: true}, nil
	}
	return &ToolResult{Output: fmt.Sprintf("Файл %s записан (%d байт).", path, len(content))}, nil
}

// --- Вспомогательные функции ----------------------------------------------------

// benchTempDir — временный каталог с очисткой после бенчмарка.
func benchTempDir(b *testing.B) string {
	b.Helper()
	dir, err := os.MkdirTemp("", "agent-bench-")
	if err != nil {
		b.Fatalf("временный каталог: %v", err)
	}
	b.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// benchAgent собирает агента со стубом LLM и набором инструментов.
func benchAgent(b *testing.B, llmStub *benchLLM, steps []llm.Response,
	tools ...Tool) *Agent {
	b.Helper()
	reg := NewToolRegistry()
	for _, tool := range tools {
		if err := reg.Register(tool); err != nil {
			b.Fatalf("регистрация инструмента: %v", err)
		}
	}
	llmStub.steps = steps
	return NewAgent(
		AgentConfig{Model: "bench-model", MaxIterations: 30},
		AgentDeps{LLM: llmStub, Registry: reg}, // WorkDir пуст — без записи сессии на диск
	)
}

// --- Бенчмарки -------------------------------------------------------------------

// BenchmarkAgent_SimpleTask — простой ReAct-цикл: один инструмент + завершение.
// Цель: < 30 секунд (с реальным LLM); здесь измеряется оверхед ядра.
func BenchmarkAgent_SimpleTask(b *testing.B) {
	dir := benchTempDir(b)
	llmStub := &benchLLM{}
	a := benchAgent(b, llmStub,
		[]llm.Response{
			toolCallStep("call_1", "bench_write",
				map[string]any{"path": "hello.txt", "content": strings.Repeat("привет ", 50)}),
			{Content: "Файл создан."},
		},
		&benchTool{dir: dir},
	)

	for i := 0; i < b.N; i++ {
		llmStub.reset()
		res, err := a.Run(context.Background(), "Создай файл hello.txt")
		if err != nil {
			b.Fatalf("run: %v", err)
		}
		_ = res
	}
}

// BenchmarkAgent_ComplexTask — сложная задача из 10 шагов инструментов
// + завершение. Цель: < 2 минут (с реальным LLM).
func BenchmarkAgent_ComplexTask(b *testing.B) {
	dir := benchTempDir(b)
	llmStub := &benchLLM{}

	var steps []llm.Response
	for i := 1; i <= 10; i++ {
		steps = append(steps, toolCallStep(fmt.Sprintf("call_%d", i), "bench_write",
			map[string]any{
				"path":    fmt.Sprintf("part%d.txt", i),
				"content": strings.Repeat(fmt.Sprintf("часть %d ", i), 200),
			}))
	}
	steps = append(steps, llm.Response{Content: "Все части записаны."})

	a := benchAgent(b, llmStub, steps, &benchTool{dir: dir})

	for i := 0; i < b.N; i++ {
		llmStub.reset()
		res, err := a.Run(context.Background(), "Создай десять частей документа")
		if err != nil {
			b.Fatalf("run: %v", err)
		}
		_ = res
	}
}

// BenchmarkToolExecution — скорость выполнения одного инструмента (запись
// файла). Цель: < 100 мс на вызов без shell_exec.
func BenchmarkToolExecution(b *testing.B) {
	dir := benchTempDir(b)
	tool := &benchTool{dir: dir}
	args := map[string]any{"path": "out.txt", "content": strings.Repeat("данные ", 100)}

	for i := 0; i < b.N; i++ {
		tr, err := tool.Execute(context.Background(), args)
		if err != nil || tr.IsError {
			b.Fatalf("execute: %v", err)
		}
	}
}

// BenchmarkMemorySummarization — суммаризация истории краткосрочной памяти
// при переполнении бюджета. Цель: < 5 секунд (с реальным LLM); здесь —
// оверхед оценки токенов, нарезки и кэша Summarizer.
func BenchmarkMemorySummarization(b *testing.B) {
	stm := memory.NewShortTermMemory(
		memory.ShortTermConfig{MaxTokens: 200, KeepLastMessages: 4, SummarizeThreshold: 0.5},
		&benchLLM{},
	)
	ctx := context.Background()

	for i := 0; i < b.N; i++ {
		// Уникальный контент — иначе Summarizer берёт ответ из кэша по хэшу.
		stm.Add(llm.Message{
			Role:    "user",
			Content: fmt.Sprintf("сообщение #%d: ", i) + strings.Repeat("подробности контекста ", 40),
		})
		if err := stm.SummarizeIfNeeded(ctx, 200); err != nil {
			b.Fatalf("summarize: %v", err)
		}
	}
}

// BenchmarkContextBuilding — сборка стартового контекста для LLM:
// системный промпт + поиск по долгосрочной памяти (50 записей) +
// контекст проекта + задача.
func BenchmarkContextBuilding(b *testing.B) {
	ctx := context.Background()

	lt, err := memory.NewFileBasedMemory(benchTempDir(b), 100)
	if err != nil {
		b.Fatalf("долгосрочная память: %v", err)
	}
	for i := 0; i < 50; i++ {
		err := lt.Store(fmt.Sprintf("fact/%d контекст проекта", i),
			strings.Repeat(fmt.Sprintf("факт %d: ", i)+"стек и решения кодовой базы ", 10), nil)
		if err != nil {
			b.Fatalf("store: %v", err)
		}
	}

	a := NewAgent(
		AgentConfig{Model: "bench-model"},
		AgentDeps{
			LLM:      &benchLLM{},
			Registry: NewToolRegistry(),
			LongTerm: lt,
			ProjectContext: func(ctx context.Context, task string) (string, error) {
				return strings.Repeat("контекст проекта: требования и архитектура. ", 300), nil
			},
		},
	)

	task := "Задача: " + strings.Repeat("требование к системе ", 50)
	for i := 0; i < b.N; i++ {
		msgs, err := a.buildMessages(ctx, task)
		if err != nil {
			b.Fatalf("buildMessages: %v", err)
		}
		_ = msgs
	}
}
