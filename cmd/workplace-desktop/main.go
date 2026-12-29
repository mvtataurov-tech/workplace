// Точка входа десктопного приложения workplace на Wails v2: запускает
// веб-сервер из internal/web в фоновом режиме и открывает его интерфейс
// в нативном окне (WebView2 на Windows, WKWebView на macOS, WebKitGTK
// на Linux).
//
// Окно загружает интерфейс напрямую по http://127.0.0.1:<порт>: SSE и
// WebSocket работают как в браузере, фронтенд не требует изменений.
// Встроенная страница-заглушка (frontend/dist) лишь переадресует окно
// на локальный сервер в OnDomReady.
//
// Жизненным циклом окна управляет desktop.App (internal/desktop): там
// колбэки, watchdog выхода и graceful shutdown — без зависимости от GUI,
// поэтому проверяется go test -race. Здесь остаётся только сборка зависимостей
// и обвязка к runtime.Quit / runtime.WindowExecJS.
//
// Запуск:
//
//	go run -tags production ./cmd/workplace-desktop            # окно 1200x800, порт — эфемерный
//	go run -tags production ./cmd/workplace-desktop -width 1440 -height 900
//	go run -tags production ./cmd/workplace-desktop -dir /path/to/project
//	go run -tags production ./cmd/workplace-desktop -debug-addr 127.0.0.1:6060   # pprof + /metrics
//
// DevTools: флаг -devtools действует только в отладочной сборке
// (wails build -debug либо go build без -tags production). В релизной
// сборке (тег production — режим по умолчанию у wails build) F12/Ctrl+Shift+I
// отключены; теги production проставлены во всех целях Makefile явно, а не
// расчитаны на дефолт CLI.
//
// Порт по умолчанию — 127.0.0.1:0: ОС выбирает свободный порт, поэтому
// несколько окон и параллельный workplace-web не конфликтуют.
//
// Завершение: закрытие окна или Ctrl+C/SIGTERM → graceful shutdown
// HTTP-сервера (окно — до 2 секунд, чтобы не подвисать в GUI-потоке;
// активные SSE-стримы и сборки отменяются сигнальным контекстом сразу).
//
// Системные требования:
//
//	Linux:   libgtk-3-dev + libwebkit2gtk-4.0-dev (или 4.1 + тег webkit2_41)
//	Windows: WebView2 Runtime (входит в Win10/11); сборка без CGO
//	macOS:   Xcode Command Line Tools (WKWebView — часть системы)
package main

import (
	"context"
	"embed"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/runtime"

	"github.com/mvtataurov-tech/workplace/internal/app"
	"github.com/mvtataurov-tech/workplace/internal/assembly"
	"github.com/mvtataurov-tech/workplace/internal/desktop"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/git"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/shell"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/storage"
	"github.com/mvtataurov-tech/workplace/internal/observability"
	"github.com/mvtataurov-tech/workplace/internal/updater"
	"github.com/mvtataurov-tech/workplace/internal/version"
	"github.com/mvtataurov-tech/workplace/internal/web"
)

// assets — страница-заглушка до переадресации на локальный сервер.
//
//go:embed all:frontend/dist
var assets embed.FS

const (
	// defaultConfigPath — файл настроек LLM по умолчанию.
	defaultConfigPath = ".workplace/llm.json"
	// defaultHistoryPath — файл истории чата по умолчанию.
	defaultHistoryPath = ".workplace/chat-history.json"
	// windowTitle — заголовок нативного окна.
	windowTitle = "Workplace"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:0",
		"адрес прослушивания (host:port; порт 0 — свободный выбирает ОС)")
	configPath := flag.String("config", defaultConfigPath,
		"JSON-файл настроек LLM (его редактирует окно «Настройки")
	historyPath := flag.String("history", defaultHistoryPath,
		"файл истории чата (пустая строка — не сохранять между запусками)")
	projectDir := flag.String("dir", ".",
		"корень проекта (.workplace/, git-репозиторий, сборка)")
	webConfigPath := flag.String("web-config", web.DefaultWebConfigPath,
		"YAML-конфигурация веб-сервера (секция web)")
	allowRemote := flag.Bool("allow-remote", false,
		"разрешить доступ не с localhost (для -addr вне loopback)")
	winWidth := flag.Int("width", 1200, "ширина окна, px")
	winHeight := flag.Int("height", 800, "высота окна, px")
	devtools := flag.Bool("devtools", false,
		"панель разработчика при старте (только отладочная сборка; в релизе игнорируется)")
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

	// Защита от случайного наружного exposure (как в cmd/workplace-web).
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
	// OpenDefaultProject при фатальной ошибке может вернуть nil Project —
	// defer без проверки привёл бы к панике при выходе из main.
	if project != nil {
		defer project.Close()
	}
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
		}
	}

	// Infrastructure-слой проекта (зеркалит cmd/workplace-web).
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

	// Проекты и AI-агент — общая сборка с веб-версией.
	projectMgr, agentSvc := assembly.ProjectsAndAgent(assembly.Deps{
		ProjectDir: *projectDir, Project: project, Git: gitMgr,
		Artifacts: artifactStore, Tasks: taskSvc, Shell: shellRunner,
	})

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
		Shell:        shellRunner,
		CI:           ciGen,
		Projects:     projectMgr,
		Agent:        agentSvc,
		Updater:      upd,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "ошибка настройки: %v\n", err)
		os.Exit(1)
	}

	// Агент использует те же настройки LLM, что и чат.
	agentSvc.SetLLMSource(srv.AgentProvider)

	// Конфигурация прочитана, сервер создан — обновление подтверждено:
	// маркер и резервный .old больше не нужны.
	if err := upd.ConfirmStartup(); err != nil {
		fmt.Fprintf(os.Stderr, "предупреждение: подтверждение обновления: %v\n", err)
	}

	// Слушаем до создания окна: при порте 0 ОС сразу отдаёт свободный порт,
	// и URL для окна известен заранее. Ошибку bind видим до окна.
	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ошибка прослушивания %s: %v\n", listenAddr, err)
		os.Exit(1)
	}

	// Контекст запросов — производный от сигнального: по Ctrl+C/SIGTERM
	// активные стримы и сборки отменяются, соединения закрываются.
	reqCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	authLabel := "выкл"
	if webCfg.Auth.Enabled && webCfg.Auth.Configured() {
		authLabel = string(webCfg.Auth.Type) + " " + maskSecretForLog(&webCfg)
	}

	// Фон окна — цвет заглушки, чтобы переадресация не давала вспышку.
	bgR, bgG, bgB, err := desktop.ParseHexColor(desktop.StubBackgroundLight)
	if err != nil {
		fmt.Fprintf(os.Stderr, "предупреждение: %v\n", err)
	}

	// Колбэки окна и graceful shutdown — в desktop.App (тестируется под -race).
	d := desktop.NewApp(desktop.Options{
		ReqCtx:   reqCtx,
		Listener: ln,
		Handler:  srv,
		LogLine: fmt.Sprintf("окно %dx%d  (настройки: %s, история: %s, сессии: %s, auth: %s)",
			*winWidth, *winHeight, *configPath, historyLabel(*historyPath), sessionsDir, authLabel),
		Quit: runtime.Quit,
		Navigate: func(ctx context.Context, url string) error {
			return runtime.WindowExecJS(ctx, fmt.Sprintf("window.location.replace(%q);", url))
		},
	})

	// wails.Run блокирует main-поток до закрытия окна (требование GTK/Cocoa).
	if err := wails.Run(&options.App{
		Title:            windowTitle,
		Width:            *winWidth,
		Height:           *winHeight,
		BackgroundColour: &options.RGBA{R: bgR, G: bgG, B: bgB, A: 255},
		AssetServer:      &assetserver.Options{Assets: assets},
		OnStartup:        d.Startup,
		OnDomReady:       func(ctx context.Context) { d.DomReady(ctx) },
		OnBeforeClose:    d.BeforeClose,
		// Debug-опции игнорируются в релизной сборке (тег production):
		// DevTools и хоткеи F12/Ctrl+Shift+I в ней отключены самим Wails.
		Debug: options.Debug{OpenInspectorOnStartup: *devtools},
	}); err != nil {
		fmt.Fprintf(os.Stderr, "ошибка окна: %v\n", err)
		os.Exit(1)
	}
	fmt.Fprintln(os.Stderr, "workplace-desktop: остановлен")
}

func historyLabel(p string) string {
	if p == "" {
		return "не сохраняется"
	}
	return p
}

// maskSecretForLog — маскировка секрета аутентификации для стартового лога.
func maskSecretForLog(cfg *web.WebConfig) string {
	switch cfg.Auth.Type {
	case web.AuthBasic:
		return "user=" + cfg.Auth.Username
	default:
		return "key=" + web.MaskSecret(cfg.Auth.APIKey)
	}
}
