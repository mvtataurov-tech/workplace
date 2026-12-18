// Точка входа TUI-приложения workplace.
//
// Запуск:
//
//	# OpenAI (ключ из переменной окружения)
//	WORKPLACE_LLM_API_KEY=sk-... go run ./cmd/workplace
//
//	# LM Studio / Ollama (конфиг из JSON-файла)
//	go run ./cmd/workplace -config configs/llm-studio.example.json
package main

import (
	"flag"
	"fmt"
	"os"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
	"github.com/mvtataurov-tech/workplace/internal/ui"
)

func main() {
	configPath := flag.String("config", "", "путь к JSON-конфигурации LLM (endpoint, apiKey, model)")
	flag.Parse()

	// Загружаем конфигурацию LLM: JSON-файл + переменные окружения.
	cfg, err := llm.LoadConfig(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ошибка загрузки конфига LLM: %v\n", err)
		os.Exit(1)
	}

	// Кэш ответов, журнал ошибок и настройки llm: из .workplace/config.yaml.
	project, warns := llm.OpenDefaultProject()
	// OpenDefaultProject при фатальной ошибке инициализации может вернуть
	// nil Project — defer без проверки привёл бы к панике (nil pointer
	// dereference) при выходе из main.
	if project != nil {
		defer project.Close()
	}
	client, cfgErr := project.NewClient(cfg)
	if cfgErr != nil {
		warns = append(warns, cfgErr)
	}

	// Создаём LLM-клиент и передаём его в TUI.
	app := ui.NewAppWithClient(client)
	for _, w := range warns {
		app.ShowWarning(w.Error())
	}

	// tea.WithAltScreen — работаем в альтернативном буфере экрана,
	// чтобы интерфейс не смешивался с выводом терминала.
	p := tea.NewProgram(app, tea.WithAltScreen())

	if _, err := p.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "ошибка запуска TUI: %v\n", err)
		os.Exit(1)
	}
}
