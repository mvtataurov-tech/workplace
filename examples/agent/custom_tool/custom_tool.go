// Command custom_tool — пример собственного инструмента AI-агента
// (AGENT-TEST-05): инструмент upper_case реализует интерфейс agent.Tool
// и регистрируется в общем реестре рядом со встроенными.
//
// Запуск:
//
//	WORKPLACE_LLM_ENDPOINT=http://localhost:1234/v1 \
//	go run ./examples/agent/custom_tool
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

// --- Собственный инструмент ------------------------------------------------------

// UpperCaseTool — переводит строку в верхний регистр. Показывает полный
// контракт agent.Tool: имя (snake_case), описание для LLM, JSON Schema
// параметров и Execute.
type UpperCaseTool struct{}

// Name — уникальное имя инструмента (^[a-z][a-z0-9_]*$).
func (t *UpperCaseTool) Name() string { return "upper_case" }

// Description — описание для LLM: модель видит его в списке инструментов.
func (t *UpperCaseTool) Description() string {
	return "Переводит переданную строку в ВЕРХНИЙ РЕГИСТР. " +
		"Параметры: text — исходная строка."
}

// Parameters — JSON Schema аргументов для Function Calling.
func (t *UpperCaseTool) Parameters() agent.Schema {
	return agent.Schema{
		Type: "object",
		Properties: map[string]*agent.Property{
			"text": {Type: "string", Description: "Исходная строка"},
		},
		Required: []string{"text"},
	}
}

// Execute выполняет инструмент. Предметные ошибки (неверные аргументы, нет
// совпадений) возвращаются как ToolResult с IsError — цикл агента продолжится;
// Go-ошибкой обозначается сбой самого инструмента.
func (t *UpperCaseTool) Execute(ctx context.Context, args map[string]any) (*agent.ToolResult, error) {
	text, ok := args["text"].(string)
	if !ok || strings.TrimSpace(text) == "" {
		return &agent.ToolResult{
			Output:  "upper_case: обязателен аргумент text (непустая строка)",
			IsError: true,
		}, nil
	}
	return &agent.ToolResult{
		Output:   strings.ToUpper(text),
		Metadata: map[string]any{"bytes": len(text)},
	}, nil
}

// --- Запуск агента -----------------------------------------------------------------

func envOr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func main() {
	client := llm.NewLLMClient(llm.Config{
		Endpoint: envOr("WORKPLACE_LLM_ENDPOINT", "http://localhost:1234/v1"),
		APIKey:   envOr("WORKPLACE_LLM_API_KEY", "lm-studio"),
		Model:    envOr("WORKPLACE_LLM_MODEL", "qwen2.5-coder"),
	})

	reg := agent.NewToolRegistry()
	// Новый инструмент + стандартный think; RegisterAll пропускает
	// зарезервированное attempt_completion (его обрабатывает ядро).
	if err := tools.RegisterAll(reg,
		&UpperCaseTool{},
		tools.NewThinkTool(),
	); err != nil {
		fmt.Fprintln(os.Stderr, "реестр инструментов:", err)
		os.Exit(1)
	}

	a := agent.NewAgent(
		agent.AgentConfig{Model: envOr("WORKPLACE_LLM_MODEL", "qwen2.5-coder")},
		agent.AgentDeps{
			LLM:       client,
			Registry:  reg,
			SessionID: "example-custom-tool",
			// Колбэки — для отображения хода агента в своём UI/логе.
			Callbacks: agent.AgentCallbacks{
				OnStepStart: func(iteration int, toolName string, args map[string]any) {
					fmt.Printf("🔧 шаг %d: %s\n", iteration, toolName)
				},
				OnObservation: func(iteration int, res *agent.ToolResult) {
					fmt.Printf("   → %s\n", strings.TrimSpace(res.Output))
				},
			},
		},
	)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	res, err := a.Run(ctx, "Переведи строку «hello workplace agent» в верхний регистр "+
		"инструментом upper_case и верни результат через attempt_completion.")
	if err != nil {
		fmt.Fprintln(os.Stderr, "ошибка:", err)
	}
	fmt.Println("Итог:", res.FinalAnswer)
}
