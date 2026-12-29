// Точка входа TUI-приложения workplace.
//
// Запуск:
//
//	# OpenAI (ключ из переменной окружения)
//	WORKPLACE_LLM_API_KEY=sk-... go run ./cmd/workplace
//
//	# LM Studio / Ollama (конфиг из JSON-файла)
//	go run ./cmd/workplace -config configs/llm-studio.example.json
//
//	# Отладка: pprof + метрики Prometheus на 127.0.0.1:6060
//	go run ./cmd/workplace -debug-addr 127.0.0.1:6060
//
// Конфигурация LLM: если файл .workplace/llm.json отсутствует или пуст,
// он автоматически создаётся со значениями по умолчанию — локальный Ollama
// (http://127.0.0.1:11435/v1, qwen2.5-coder:1.5b, provider "ollama",
// пустой apiKey). Переменные окружения WORKPLACE_LLM_* перекрывают файл.
//
// Таск-трекер: метаданные задач хранятся в SQLite (.workplace/tasks.db);
// стор выбирается при создании App (ui.NewAppWithConfig → app.InitTaskStore):
// SQLite-first, при недоступной БД — fallback на файловое хранилище.
// Если БД пуста, а legacy-задачи .workplace/features/*.md и
// .workplace/stories/*.md уже есть, приложение предупреждает в чате и
// советует выполнить миграцию метаданных:
//
//	go run ./cmd/migrate-tasks [-dry-run]
package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
	"github.com/mvtataurov-tech/workplace/internal/observability"
	"github.com/mvtataurov-tech/workplace/internal/ui"
)

func main() {
	configPath := flag.String("config", llm.DefaultLLMConfigPath,
		"путь к JSON-конфигурации LLM (endpoint, apiKey, model, provider); "+
			"при отсутствии или пустоте файл создаётся со значениями по умолчанию (локальный Ollama)")
	debugAddr := flag.String("debug-addr", os.Getenv(observability.EnvDebugAddr),
		"адрес debug-сервера: /debug/pprof/* и /metrics (пусто — выключен; env WORKPLACE_DEBUG_ADDR)")
	flag.Parse()

	// Загружаем конфигурацию LLM: JSON-файл + переменные окружения.
	// Отсутствующий файл создаётся со значениями по умолчанию.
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

	// Debug-сервер: pprof-профили и метрики Prometheus (опционально).
	if *debugAddr != "" {
		srv, dErr := observability.Start(*debugAddr)
		if dErr != nil {
			warns = append(warns, fmt.Errorf("observability: debug-сервер %s: %w", *debugAddr, dErr))
		} else {
			defer func() { _ = srv.Shutdown(context.Background()) }()
			fmt.Fprintf(os.Stderr, "workplace: pprof — http://%s/debug/pprof/ , метрики — http://%s/metrics\n", *debugAddr, *debugAddr)
		}
	}

	// Статистика LLM-кэша (hit ratio, размер) → Prometheus.
	if c := llm.CacheOf(client); c != nil {
		observability.RegisterCacheStats(c)
	}

	// Создаём LLM-клиент и передаём его в TUI. Внутри NewAppWithConfig
	// также инициализируется таск-трекер: app.InitTaskStore открывает
	// .workplace/tasks.db (SQLite-first, fallback на FileStore) и строит
	// workapp.TaskService; предупреждения о пустой БД и legacy .md-задачах
	// показываются в чате через App.ShowWarning.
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
