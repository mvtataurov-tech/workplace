// Точка входа веб-версии workplace: чат со стримингом ответов (SSE),
// REST API этапов и таск-трекера, REST API проектов (режимы Production /
// Stalker), стриминг сборки, push-события, CI-генерация и редактор
// настроек в браузере.
//
// Запуск:
//
//	go run ./cmd/workplace-web                       # http://127.0.0.1:8080
//	go run ./cmd/workplace-web -addr 127.0.0.1:9000
//	go run ./cmd/workplace-web -dir /path/to/project
//	go run ./cmd/workplace-web -debug-addr 127.0.0.1:6060   # pprof + /metrics
//
// Конфигурация веб-сервера — секция web в .workplace/config.yaml плюс
// переменные окружения WORKPLACE_WEB_* (host, port, auth, rate limit).
// Настройки LLM, сохранённые в интерфейсе, пишутся в файл -config
// (по умолчанию .workplace/llm.json). История чата хранится в
// .workplace/chat-history.json; снапшоты сессий — в .workplace/sessions/.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/mvtataurov-tech/workplace/internal/app"
	"github.com/mvtataurov-tech/workplace/internal/app/agent"
	"github.com/mvtataurov-tech/workplace/internal/app/agent/tools"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/crypto"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/git"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/shell"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/storage"
	"github.com/mvtataurov-tech/workplace/internal/observability"
	"github.com/mvtataurov-tech/workplace/internal/updater"
	"github.com/mvtataurov-tech/workplace/internal/version"
	"github.com/mvtataurov-tech/workplace/internal/web"
)

// defaultConfigPath — файл настроек LLM по умолчанию.
const defaultConfigPath = ".workplace/llm.json"

// defaultHistoryPath — файл истории чата по умолчанию.
const defaultHistoryPath = ".workplace/chat-history.json"

func main() {
	addr := flag.String("addr", "", "адрес прослушивания (host:port; по умолчанию из web-конфига)")
	configPath := flag.String("config", defaultConfigPath, "JSON-файл настроек LLM (его редактирует окно «Настройки")
	historyPath := flag.String("history", defaultHistoryPath, "файл истории чата (пустая строка — не сохранять между запусками)")
	projectDir := flag.String("dir", ".", "корень проекта (.workplace/, git-репозиторий, сборка)")
	webConfigPath := flag.String("web-config", web.DefaultWebConfigPath, "YAML-конфигурация веб-сервера (секция web)")
	allowRemote := flag.Bool("allow-remote", false, "разрешить доступ не с localhost")
	debugAddr := flag.String("debug-addr", os.Getenv(observability.EnvDebugAddr),
		"адрес debug-сервера: /debug/pprof/* и /metrics (пусто — выключен; env WORKPLACE_DEBUG_ADDR)")
	flag.Parse()

	// Автообновление: до чтения конфигурации проверяем, не сорвалось ли
	// предыдущее обновление (маркер + .old), и откатываемся при необходимости.
	upd := updater.New(updater.Options{CurrentVersion: version.Version})
	if st, err := upd.CheckStartup(); err != nil {
		fmt.Fprintf(os.Stderr, "предупреждение: проверка обновления: %v\n", err)
	} else if st != nil && st.RolledBack {
		fmt.Fprintf(os.Stderr, "обновление до %s не удалось: восстановлена версия %s, перезапуск\n",
			st.NewVersion, st.OldVersion)
		if err := upd.Restart(); err != nil {
			fmt.Fprintf(os.Stderr, "ошибка перезапуска после отката: %v\n", err)
			os.Exit(1)
		}
	}

	// Конфигурация веб-сервера: файл + env override.
	webCfg, err := web.LoadWebConfig(*webConfigPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ошибка конфигурации веба: %v\n", err)
		os.Exit(1)
	}
	listenAddr := *addr
	if listenAddr == "" {
		listenAddr = webCfg.Addr()
	}

	if !web.IsLoopbackAddr(listenAddr) && !*allowRemote && !(webCfg.Auth.Enabled && webCfg.Auth.Configured()) {
		fmt.Fprintf(os.Stderr, "адрес %q доступен не только с этого компьютера, а авторизации нет.\n"+
			"Используйте 127.0.0.1:порт, включите auth в %s или добавьте -allow-remote.\n", listenAddr, *webConfigPath)
		os.Exit(2)
	}
	if webCfg.Auth.Enabled && !webCfg.Auth.Configured() {
		fmt.Fprintf(os.Stderr, "предупреждение: auth включён, но ключ/пароль не задан — проверка пропускается\n")
	}

	// Кэш ответов, журнал ошибок и секция llm из .workplace/config.yaml.
	project, warns := llm.OpenDefaultProject()
	defer project.Close()
	for _, w := range warns {
		fmt.Fprintf(os.Stderr, "предупреждение: %v\n", w)
	}

	// Debug-сервер: pprof-профили и метрики Prometheus (опционально).
	if *debugAddr != "" {
		srv, dErr := observability.Start(*debugAddr)
		if dErr != nil {
			fmt.Fprintf(os.Stderr, "предупреждение: debug-сервер %s: %v\n", *debugAddr, dErr)
		} else {
			defer func() { _ = srv.Shutdown(context.Background()) }()
			fmt.Printf("workplace-web: pprof — http://%s/debug/pprof/ , метрики — http://%s/metrics\n", *debugAddr, *debugAddr)
		}
	}

	// Infrastructure-слой проекта.
	storeDir := filepath.Join(*projectDir, storage.DefaultDir)
	artifactStore := storage.NewFileStore(storeDir)
	taskStore := storage.NewTaskStore(storeDir)
	gitMgr := git.NewGitManager(*projectDir)

	// Прикладной слой.
	stageMgr := app.NewStageManager(artifactStore, gitMgr)
	stageMgr.SetArtifactsDir(filepath.Join(storage.DefaultDir))
	taskSvc := app.NewTaskService(taskStore, gitMgr)
	ciGen := app.NewCICDGenerator(gitMgr)
	ciGen.SetOutputDir(*projectDir)
	shellRunner := shell.NewShellRunner()

	// Управление проектами: CRUD в .workplace/projects.json; select
	// переключает рабочие директории ContextBuilder и CodeGenerator
	// на репозиторий активного проекта.
	projectMgr := app.NewProjectManager(storage.NewProjectStore(storeDir))
	projectMgr.SetLogger(slog.New(slog.NewTextHandler(os.Stderr, nil)))
	builder := app.NewContextBuilder(artifactStore)
	llmClient, _ := project.NewClient(llm.Config{}) // ошибка config.yaml не мешает созданию клиента
	codeGen := app.NewCodeGenerator(llmClient, artifactStore, gitMgr)
	projectMgr.SetContextBuilder(builder)
	projectMgr.SetCodeGenerator(codeGen)
	if err := projectMgr.RestoreActive(); err != nil {
		fmt.Fprintf(os.Stderr, "предупреждение: проекты: %v\n", err)
	}

	// AI-агент: набор инструментов с режимом активного проекта («Сталкер» —
	// упрощённое одобрение и контекст без обязательных артефактов).
	// Конфигурация — секция agent в .workplace/config.yaml (необязательна).
	agentCfg, err := agent.LoadAgentConfig(filepath.Join(*projectDir, llm.DefaultProjectConfigPath))
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			fmt.Fprintf(os.Stderr, "предупреждение: конфигурация агента: %v\n", err)
		}
		agentCfg = &agent.AgentConfig{} // нет конфига — значения по умолчанию
	}
	registry := agent.NewToolRegistry()
	if err := tools.RegisterAll(registry, tools.NewAdvancedTools(tools.AdvancedDeps{
		RootDir:        *projectDir,
		Shell:          shellRunner,
		GitCLI:         shellRunner,
		Git:            gitMgr,
		Artifacts:      artifactStore,
		ContextBuilder: builder,
		Tasks:          taskSvc,
		ProjectMode:    projectMgr.ActiveMode,
	})...); err != nil {
		fmt.Fprintf(os.Stderr, "предупреждение: инструменты агента: %v\n", err)
	}
	agentSvc := web.NewAgentService(llmClient, registry, *agentCfg)
	agentSvc.SetWorkDir(*projectDir)
	agentSvc.SetProjectModeProvider(projectMgr.ActiveMode)
	agentSvc.SetLogger(slog.New(slog.NewTextHandler(os.Stderr, nil)))
	// Изоляция workspace: stash изменений пользователя + ветка agent/wip-*
	// на время сессии, ревью изменений после завершения.
	agentSvc.SetGitManager(gitMgr)

	// Сессии: persistence в .workplace/sessions/, TTL из конфигурации.
	sessionsDir := webCfg.SessionsDir
	if !filepath.IsAbs(sessionsDir) {
		sessionsDir = filepath.Join(*projectDir, sessionsDir)
	}
	sessionMgr := app.NewSessionManager(app.SessionOptions{
		TTL:        webCfg.SessionTimeout,
		PersistDir: sessionsDir,
	})

	srv, err := web.New(web.Options{
		ConfigPath:   *configPath,
		HistoryPath:  *historyPath,
		AllowAnyHost: *allowRemote,
		Project:      project,
		WebConfig:    &webCfg,
		Sessions:     sessionMgr,
		Stages:       stageMgr,
		Tasks:        taskSvc,
		Projects:     projectMgr,
		Shell:        shellRunner,
		CI:           ciGen,
		Agent:        agentSvc,
		Updater:      upd,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "ошибка настройки: %v\n", err)
		if errors.Is(err, crypto.ErrDecryptionFailed) {
			fmt.Fprintf(os.Stderr, "Ключ API в %s зашифрован другим мастер-паролем. Задайте верный пароль переменной окружения %s.\n",
				*configPath, llm.EnvMasterPassword)
		}
		os.Exit(1)
	}

	// Конфигурация прочитана, сервер создан — обновление подтверждено:
	// маркер и резервный .old больше не нужны.
	if err := upd.ConfirmStartup(); err != nil {
		fmt.Fprintf(os.Stderr, "предупреждение: подтверждение обновления: %v\n", err)
	}

	httpSrv := &http.Server{
		Addr:              listenAddr,
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
		// WriteTimeout не задаём: SSE-ответ живёт столько, сколько генерируется.
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Контекст запросов — производный от сигнального: по Ctrl+C активные
	// стримы и сборки отменяются, соединения закрываются.
	httpSrv.BaseContext = func(net.Listener) context.Context { return ctx }

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := httpSrv.Shutdown(shutdownCtx); err != nil {
			_ = httpSrv.Close() // активные стримы не ждём
		}
	}()

	authLabel := "выкл"
	if webCfg.Auth.Enabled && webCfg.Auth.Configured() {
		authLabel = string(webCfg.Auth.Type) + " " + MaskSecretForLog(&webCfg)
	}
	fmt.Printf("workplace-web: http://%s  (настройки: %s, история: %s, сессии: %s, auth: %s, остановка: Ctrl+C)\n",
		listenAddr, *configPath, historyLabel(*historyPath), sessionsDir, authLabel)
	if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintf(os.Stderr, "ошибка сервера: %v\n", err)
		os.Exit(1)
	}
}

func historyLabel(p string) string {
	if p == "" {
		return "не сохраняется"
	}
	return p
}

// MaskSecretForLog — маскировка секрета аутентификации для стартового лога.
func MaskSecretForLog(cfg *web.WebConfig) string {
	switch cfg.Auth.Type {
	case web.AuthBasic:
		return "user=" + cfg.Auth.Username
	default:
		return "key=" + web.MaskSecret(cfg.Auth.APIKey)
	}
}
