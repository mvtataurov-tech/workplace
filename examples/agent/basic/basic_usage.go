// Command basic_usage — пример программного запуска AI-агента workplace
// (AGENT-TEST-05): реестр инструментов из стандартного набора, агент
// выполняет задачу и печатает итог.
//
// Запуск (нужен OpenAI-совместимый LLM с поддержкой function calling):
//
//	WORKPLACE_LLM_ENDPOINT=http://localhost:1234/v1 \
//	WORKPLACE_LLM_API_KEY=lm-studio \
//	WORKPLACE_LLM_MODEL=qwen2.5-coder \
//	go run ./examples/agent/basic "Создай файл hello.txt с текстом Hello!"
package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/mvtataurov-tech/workplace/internal/app/agent"
	"github.com/mvtataurov-tech/workplace/internal/app/agent/tools"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

func envOr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func main() {
	task := "Создай файл hello.txt с текстом «Hello, workplace!» и заверши задачу."
	if len(os.Args) > 1 {
		task = strings.Join(os.Args[1:], " ")
	}

	// 1. LLM-клиент: любой OpenAI-совместимый API (OpenAI, LM Studio, Ollama).
	client := llm.NewLLMClient(llm.Config{
		Endpoint: envOr("WORKPLACE_LLM_ENDPOINT", "http://localhost:1234/v1"),
		APIKey:   envOr("WORKPLACE_LLM_API_KEY", "lm-studio"),
		Model:    envOr("WORKPLACE_LLM_MODEL", "qwen2.5-coder"),
	})

	// 2. Реестр инструментов: запись/чтение файлов и явное рассуждение.
	reg := agent.NewToolRegistry()
	if err := tools.RegisterAll(reg,
		tools.NewFileWriteTool("."),
		tools.NewFileReadTool("."),
		tools.NewThinkTool(),
	); err != nil {
		fmt.Fprintln(os.Stderr, "реестр инструментов:", err)
		os.Exit(1)
	}

	// 3. Агент: WorkDir включает сохранение сессий в .workplace/agent-sessions.
	a := agent.NewAgent(
		agent.AgentConfig{
			Model:         envOr("WORKPLACE_LLM_MODEL", "qwen2.5-coder"),
			MaxIterations: 20,
		},
		agent.AgentDeps{
			LLM:       client,
			Registry:  reg,
			WorkDir:   ".",
			SessionID: "example-basic",
		},
	)

	// 4. Запуск ReAct-цикла с таймаутом и отменой по Ctrl+C.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	res, err := a.Run(ctx, task)
	if err != nil {
		fmt.Fprintln(os.Stderr, "агент завершился с ошибкой:", err)
	}
	if res == nil {
		os.Exit(1)
	}

	// 5. Итог.
	fmt.Println("Итог:", res.FinalAnswer)
	fmt.Printf("Итераций: %d · шагов: %d · токенов: %d · время: %s\n",
		res.Iterations, len(res.Steps), res.TotalTokens, res.Duration.Round(time.Millisecond))
	for _, f := range res.FilesChanged {
		fmt.Println("Изменён файл:", f)
	}
	for i, s := range res.Steps {
		status := "ok"
		if s.IsError {
			status = "ошибка"
		}
		fmt.Printf("  шаг %d: %s (%d мс, %s)\n", i+1, s.Tool, s.DurationMS, status)
	}
}
