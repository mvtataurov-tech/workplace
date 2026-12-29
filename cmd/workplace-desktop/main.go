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
// Локальный LLM-движок: desktop.OllamaManager (тот же пакет internal/desktop)
// запускает `ollama serve` на 127.0.0.1:11435 с изолированными моделями
// (.workplace/ollama_models), а OllamaProvisioner при первом запуске скачивает
// бинарник и тянет лёгкую модель. Жизненный цикл привязан к окну: асинхронный
// старт в OnStartup, Stop() после возврата wails.Run — без висячих процессов
// `ollama serve` в системе пользователя.
//
// Встроенный бинарник Ollama: если сборка выполнена через
// make build-desktop-wails-{linux,windows,macos}, Makefile заранее скачал
// бинарник в assets/ollama/, а //go:embed (ollama_bundle.go) впёк его в
// приложение. На старте extractBundledOllama распаковывает его в
// .workplace/bin/ — провижинер видит установленным и пропускает скачивание
// ~1 GB. В сборке без этих целей (go build / go run) распаковка — no-op,
// и бинарник скачивается провижинером как раньше.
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
// активные SSE-стримы и сборки отменяются сигнальным контекстом сразу),
// затем остановка Ollama (SIGINT/Kill с grace-периодом).
//
// Сигнальный контекст — корневой для всего приложения: signal.NotifyContext
// создаётся до сборки зависимостей и передаётся в shell-runner
// (shell.WithBaseContext), AI-агент (assembly.ProjectsAndAgent → Deps.Ctx),
// desktop.App (Options.ReqCtx) и провижининг Ollama, поэтому горутины агента
// и shell-процессы не выживают после остановки сервера (завершаются в течение
// desktop.DefaultShutdownTimeout — см. TestMain_GracefulShutdown_*).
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
		"JSON-файл настроек LLM (его редактирует окно «Настройки»)")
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

	// Корневой сигнальный контекст приложения. Создаётся до сборки
	// зависимостей и передаётся всем долгоживущим сервисам — shell-runner,
	// AI-агенту (assembly.ProjectsAndAgent), HTTP-серверу (desktop.App) и
	// провижинингу Ollama: по SIGINT/SIGTERM (Ctrl+C) активные горутины и
	// shell-процессы получают отмену и не выживают после остановки сервера.
	rootCtx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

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
	// OpenDefaultProject при фатальной ошибке инициализации может вернуть
	// nil Project — defer без проверки привёл бы к панике при выходе из main.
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
			warns = append(warns, fmt.Errorf("observability: debug-сервер %s: %w", *debugAddr, dErr))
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
	// Базовый контекст раннера — корневой сигнальный: shell-команды, запущенные
	// с context.Background() (агент и фоновые инструменты), наследуют отмену
	// SIGINT/SIGTERM и не переживают остановку сервера.
	shellRunner := shell.NewShellRunner(shell.WithBaseContext(rootCtx))

	// Проекты и AI-агент — общая сборка с веб-версией. Ctx — корневой
	// сигнальный контекст: сервис отменяет активные сессии при остановке.
	projectMgr, agentSvc := assembly.ProjectsAndAgent(assembly.Deps{
		ProjectDir: *projectDir, Project: project, Git: gitMgr,
		Artifacts: artifactStore, Tasks: taskSvc, Shell: shellRunner,
		Ctx: rootCtx,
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
	// ReqCtx — корневой сигнальный контекст: по Ctrl+C/SIGTERM активные стримы
	// и сборки отменяются, соединения закрываются.
	d := desktop.NewApp(desktop.Options{
		ReqCtx:   rootCtx,
		Listener: ln,
		Handler:  srv,
		LogLine: fmt.Sprintf("окно %dx%d  (настройки: %s, история: %s, сессии: %s, auth: %s)",
			*winWidth, *winHeight, *configPath, historyLabel(*historyPath), sessionsDir, authLabel),
		Quit: runtime.Quit,
		Navigate: func(ctx context.Context, url string) error {
			runtime.WindowExecJS(ctx, fmt.Sprintf("window.location.replace(%q);", url))
			return nil
		},
	})

	// ── Локальный LLM-движок (Ollama) ─────────────────────────────────────────
	//
	// Менеджер создаётся до wails.Run и владеет субпроцессом `ollama serve`
	// (127.0.0.1:11435, модели в .workplace/ollama_models). Тот же экземпляр
	// передаётся провижинеру через ProvisionOptions.Manager — это шов, чтобы
	// EnsureOllamaReady запускал именно наш менеджер, а Stop() после возврата
	// из wails.Run останавливал тот же процесс (а не сироту от внутреннего
	// экземпляра провижинера).
	ollamaMgr := desktop.NewOllamaManager(desktop.OllamaOptions{Logf: ollamaLogf})

	// provCtx управляет только провижинингом (polling готовности, pull модели,
	// ретраи): его отмена прерывает ожидание, но не убивает движок — жизненным
	// циклом процесса владеет менеджер (Stop). Производный от корневого
	// сигнального контекста: Ctrl+C/SIGTERM прерывает и провижининг. Контекст
	// создан здесь, а не в OnStartup, чтобы последовательность остановки была
	// детерминированной, даже если окно умрёт раньше колбэка.
	ollamaCtx, cancelOllama := context.WithCancel(rootCtx)
	defer cancelOllama()

	// appCtxCh доставляет Wails-контекст из OnStartup в горутину провижининга:
	// runtime.EventsEmit требует ctx с встроенным RuntimeContext (голый
	// context.Background() для событий не подходит).
	appCtxCh := make(chan context.Context, 1)

	// Провижининг асинхронный: первый запуск скачивает бинарник (~1 GB) и тянет
	// модель — блокировать OnStartup (и создание окна) нельзя. Ошибки внутри
	// не фатальны: см. ensureLocalLLM.
	ollamaDone := make(chan struct{})
	go func() {
		defer close(ollamaDone)
		ensureLocalLLM(appCtxCh, ollamaCtx, ollamaMgr, *projectDir, *configPath)
	}()

	// wails.Run блокирует main-поток до закрытия окна (требование GTK/Cocoa).
	runErr := wails.Run(&options.App{
		Title:            windowTitle,
		Width:            *winWidth,
		Height:           *winHeight,
		BackgroundColour: &options.RGBA{R: bgR, G: bgG, B: bgB, A: 255},
		AssetServer:      &assetserver.Options{Assets: assets},
		OnStartup: func(ctx context.Context) {
			d.Startup(ctx)
			// Отдаём Wails-контекст горутине провижининга для событий UI
			// (буферизованный канал + default — не блокируем GUI-поток).
			select {
			case appCtxCh <- ctx:
			default:
			}
		},
		OnDomReady: func(ctx context.Context) { d.DomReady(ctx) },
		OnBeforeClose:    d.BeforeClose,
		// Debug-опции игнорируются в релизной сборке (тег production):
		// DevTools и хоткеи F12/Ctrl+Shift+I в ней отключены самим Wails.
		Debug: options.Debug{OpenInspectorOnStartup: *devtools},
	})

	// ── Остановка Ollama ──────────────────────────────────────────────────────
	//
	// Окно закрылось (или wails.Run вернул ошибку) — гасим движок до выхода,
	// чтобы не оставлять висячий `ollama serve` в системе пользователя:
	//
	//  1. cancelOllama() — прерываем pull модели и polling готовности;
	//  2. <-ollamaDone   — ждём завершения горутины провижининга, чтобы Stop()
	//     не пересёкся с параллельным Start внутри EnsureOllamaReady (отмена
	//     provCtx гарантированно разблокирует и waitReady, и ретраи);
	//  3. Stop()         — SIGINT на Unix / Kill на Windows, grace до 5 секунд
	//     с эскалацией до SIGKILL; идемпотентен (Stop без Start — no-op).
	//
	// OnBeforeClose здесь не используется: он вызывается из GUI-потока и гасит
	// только HTTP-сервер, а Stop с grace-периодом не должен подвисать в нём.
	cancelOllama()
	<-ollamaDone
	if err := ollamaMgr.Stop(); err != nil {
		fmt.Fprintf(os.Stderr, "workplace-desktop: остановка Ollama: %v\n", err)
	}

	if runErr != nil {
		fmt.Fprintf(os.Stderr, "ошибка окна: %v\n", runErr)
		os.Exit(1)
	}
	fmt.Fprintln(os.Stderr, "workplace-desktop: остановлен")
}

// ── Инициализация локального LLM-движка ─────────────────────────────────────

// ensureLocalLLM — подготовка Ollama на этапе инициализации приложения.
// Выполняется в отдельной горутине, чтобы создание окна не ждало скачивание
// бинарника и загрузку модели.
//
// appCtxCh — Wails-контекст из OnStartup (нужен для runtime.EventsEmit);
// provCtx  — отмена провижининга: закрытие окна / Ctrl+C прерывает pull и polling.
//
// Отказ не роняет приложение, а деградирует его:
//
//   - движок жив, но модель не докачалась → событие "ollama:degraded"
//     (движок пригоден: сработает любая загруженная модель);
//   - движок не поднялся вовсе (например, порт 11435 занят чужим процессом)
//     → fallback на облачный провайдер, если он настроен, иначе понятное
//     сообщение в логе и событие "ollama:failed" для UI.
func ensureLocalLLM(appCtxCh <-chan context.Context, provCtx context.Context,
	mgr *desktop.OllamaManager, workDir, configPath string) {

	// Ждём Wails-контекст; если окно умерло до OnStartup — provCtx уже отменён.
	var wctx context.Context
	select {
	case wctx = <-appCtxCh:
	case <-provCtx.Done():
		return
	}
	emit := func(name string, payload any) { runtime.EventsEmit(wctx, name, payload) }

	// Встроенный бинарник (make build-desktop-wails-*, см. ollama_bundle.go):
	// распаковываем в .workplace/bin ДО провижининга — затем EnsureBinary
	// видит установленным и пропускает скачивание ~1 GB с GitHub. В сборке
	// без цели make (go build / go run) встроенного бинарника нет — это
	// no-op, и провижинер скачает его сам. Ошибка распаковки тоже не фатальна:
	// провижинер повторит установку скачиванием с GitHub.
	if _, err := extractBundledOllama(workDir); err != nil {
		fmt.Fprintf(os.Stderr,
			"workplace-desktop: распаковка встроенной Ollama: %v (скачаю с GitHub)\n", err)
	}

	prov := desktop.NewOllamaProvisioner(desktop.ProvisionOptions{
		// Общий экземпляр менеджера: EnsureOllamaReady выполняет полный цикл
		// идемпотентно — бинарник → mgr.Start (порт 11435) → pull модели.
		Manager: mgr,
		Logf:    ollamaLogf,
		OnProgress: func(pct float64, msg string) {
			emit("ollama:progress", map[string]any{"percent": pct, "message": msg})
		},
	})

	if err := prov.EnsureOllamaReady(provCtx, workDir); err != nil {
		fmt.Fprintf(os.Stderr, "workplace-desktop: локальный Ollama недоступен: %v\n", err)

		switch {
		case mgr.Running():
			// Сервер поднялся, но не прошёл шаг модели (например, оборвалась
			// сеть на /api/pull): движок пригоден к работе как есть.
			emit("ollama:degraded", map[string]any{
				"error": err.Error(),
				"message": fmt.Sprintf(
					"Ollama запущена (%s), но модель %s не загружена — проверьте сеть",
					mgr.BaseURL(), desktop.DefaultOllamaModel),
			})

		default:
			// Движок не поднялся (порт занят, побитый бинарник и т.п.).
			// Пробуем резервного облачного провайдера.
			if ep, model, ok := cloudLLMFallback(configPath); ok {
				fmt.Fprintf(os.Stderr,
					"workplace-desktop: переключаю LLM на облачный провайдер %s (модель: %s)\n", ep, model)
				emit("ollama:failed", map[string]any{
					"error":    err.Error(),
					"fallback": ep,
					"message": fmt.Sprintf(
						"Локальный Ollama недоступен (%v) — используется облачный провайдер %s", err, ep),
				})
			} else {
				// Резервного провайдера нет: приложение продолжает работать,
				// пользователь видит понятную причину в логе и UI.
				msg := fmt.Sprintf("локальный Ollama не запустился: %v. "+
					"Освободите порт %s или настройте облачный провайдер в окне «Настройки».",
					err, desktop.DefaultOllamaHost)
				fmt.Fprintf(os.Stderr, "workplace-desktop: %s\n", msg)
				emit("ollama:failed", map[string]any{"error": err.Error(), "message": msg})
			}
		}
		return
	}

	emit("ollama:ready", map[string]any{"url": mgr.BaseURL()})
}

// cloudLLMFallback — настроен ли резервный облачный провайдер LLM.
//
// Источники (в порядке приоритета, как в llm.LoadConfig):
//  1. WORKPLACE_LLM_ENDPOINT / WORKPLACE_LLM_MODEL из окружения;
//  2. endpoint из llm.json (читается только файл — без env и дефолтов,
//     иначе пустой файл всегда «давал» бы OpenAI по умолчанию).
//
// ok == false, если всё указывает на localhost: тогда переключаться некуда
// и остаётся понятное сообщение. Замечание: если облачный провайдер уже
// прописан в llm.json, чат и агент работают через него без каких-либо
// правок файла — здесь только детекция и уведомление UI.
func cloudLLMFallback(configPath string) (endpoint, model string, ok bool) {
	if ep := os.Getenv(llm.EnvEndpoint); ep != "" && !llm.IsLocalEndpoint(ep) {
		return ep, os.Getenv(llm.EnvModel), true
	}
	cfg, err := llm.ReadFileConfig(configPath)
	if err == nil && cfg.Endpoint != "" && !llm.IsLocalEndpoint(cfg.Endpoint) {
		return cfg.Endpoint, cfg.Model, true
	}
	return "", "", false
}

// ollamaLogf — единый логгер OllamaManager и провижинера (stderr с префиксом,
// чтобы вывод субпроцесса `ollama serve` не смешивался с stdout приложения).
func ollamaLogf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "[OLLAMA] "+format+"\n", args...)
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
