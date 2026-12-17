// Демонстрация LLM-клиента: потоковый вывод ответа в терминал.
//
// Примеры запуска:
//
//	# OpenAI (ключ из переменной окружения)
//	WORKPLACE_LLM_API_KEY=sk-... go run ./cmd/llmdemo -prompt "Привет!"
//
//	# LM Studio
//	go run ./cmd/llmdemo -config configs/llm-studio.json
//
//	# Ollama
//	WORKPLACE_LLM_ENDPOINT=http://localhost:11434/v1 go run ./cmd/llmdemo
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

func main() {
	configPath := flag.String("config", "", "путь к JSON-конфигурации")
	prompt := flag.String("prompt", "Привет! Представься одной фразой.", "сообщение пользователя")
	model := flag.String("model", "", "модель (перекрывает конфиг)")
	flag.Parse()

	// Загружаем конфигурацию: файл + переменные окружения.
	cfg, err := llm.LoadConfig(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ошибка загрузки конфига: %v\n", err)
		os.Exit(1)
	}

	// Флаг -model имеет наивысший приоритет.
	if *model != "" {
		cfg.Model = *model
	}

	project, warns := llm.OpenDefaultProject()
	defer project.Close()
	client, cfgErr := project.NewClient(cfg)
	if cfgErr != nil {
		warns = append(warns, cfgErr)
	}
	for _, w := range warns {
		fmt.Fprintf(os.Stderr, "предупреждение: %v\n", w)
	}
	cfg = client.Config()
	if *model != "" {
		cfg.Model = *model // флаг главнее config.yaml
	}
	client.SetEventHandler(func(e llm.Event) { fmt.Fprintf(os.Stderr, "[llm] %s\n", e.Message()) })

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	fmt.Printf("Endpoint: %s\nModel:  %s\n\n", cfg.Endpoint, cfg.Model)

	// Потоковый запрос — выводим фрагменты по мере поступления.
	chunks, err := client.Stream(ctx, []llm.Message{
		{Role: "user", Content: *prompt},
	}, llm.ChatOptions{Model: *model})
	if err != nil {
		fmt.Fprintf(os.Stderr, "ошибка запуска стрима: %v\n", err)
		os.Exit(1)
	}

	for chunk := range chunks {
		if chunk.Err != nil {
			fmt.Fprintf(os.Stderr, "\nошибка стрима: %v\n", chunk.Err)
			os.Exit(1)
		}
		fmt.Print(chunk.Content)
		if chunk.Done {
			break
		}
	}
	fmt.Println()
}
