// Точка входа десктопного приложения workplace: запускает веб-сервер
// из internal/web в фоновом режиме и открывает его в нативном окне
// (github.com/webview/webview_go: GTK/WebKit2 на Linux, WKWebView на
// macOS, WebView2 на Windows).
//
// Запуск:
//
//	go run ./cmd/workplace-desktop                       # окно 1200x800, порт — эфемерный
//	go run ./cmd/workplace-desktop -width 1440 -height 900
//	go run ./cmd/workplace-desktop -dir /path/to/project
//	go run ./cmd/workplace-desktop -devtools             # панель разработчика webview
//	go run ./cmd/workplace-desktop -debug-addr 127.0.0.1:6060   # pprof + /metrics
//
// Порт по умолчанию — 127.0.0.1:0: ОС выбирает свободный порт, поэтому
// несколько окон и параллельный workplace-web не конфликтуют.
//
// Завершение: закрытие окна или Ctrl+C/SIGTERM → graceful shutdown
// HTTP-сервера (5 секунд на активные SSE-стримы и сборки).
//
// Системные требования (CGO):
//
//	Linux:   libgtk-3-dev, libwebkit2gtk-4.0-dev (Debian/Ubuntu)
//	Windows: WebView2 Runtime (входит в Win10/11)
//	macOS:   нативный WKWebView (ничего ставить не нужно)
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/webview/webview_go"

	"github.com/mvtataurov-tech/workplace/internal/app"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/git"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/shell"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/storage"
	"github.com/mvtataurov-tech/workplace/internal/observability"
	"github.com/mvtataurov-tech/workplace/internal/web"
)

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
		"панель разработчика webview (DevTools)")
	debugAddr := flag.String("debug-addr", os.Getenv(observability.EnvDebugAddr),
		"адрес debug-сервера: /debug/pprof/* и /metrics (пусто — выключен; env WORKPLACE_DEBUG_ADDR)")
	flag.Parse()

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
	if !web.IsLoopbackAddr(listenAddr) && !*allowRemote && !(webCfg.Auth.Enabled && webCfg.Auth.configured()) {
		fmt.Fprintf(os.Stderr, "адрес %q доступен не только с этого компьютера, а авторизации нет.\n"+
			"Используйте 127.0.0.1:порт, включите auth в %s или добавьте -allow-remote.\n", listenAddr, *webConfigPath)
		os.Exit(2)
	}
	if webCfg.Auth.Enabled && !webCfg.Auth.configured() {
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
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "ошибка настройки: %v\n", err)
		os.Exit(1)
	}

	// Слушаем до создания окна: при порте 0 ОС сразу отдаёт свободный
	// порт, и URL для webview известен заранее. Ошибку bind видим до окна.
	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ошибка прослушивания %s: %v\n", listenAddr, err)
		os.Exit(1)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	appURL := fmt.Sprintf("http://127.0.0.1:%d/", port)

	// Контекст запросов — производный от сигнального: по Ctrl+C/SIGTERM
	// активные стримы и сборки отменяются, соединения закрываются.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	httpSrv := &http.Server{
		Addr:              ln.Addr().String(),
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
		// WriteTimeout не задаём: SSE-ответ живёт столько, сколько генерируется.
	}
	httpSrv.BaseContext = func(net.Listener) context.Context { return ctx }

	serveErr := make(chan error, 1)
	go func() { serveErr <- httpSrv.Serve(ln) }()

	// Нативное окно. webview.New на Linux без GTK/WebKit2 паникует —
	// превращаем панику в понятную ошибку.
	w, err := newWindow(*devtools)
	if err != nil {
		_ = httpSrv.Close()
		fmt.Fprintf(os.Stderr, "ошибка окна: %v\n", err)
		os.Exit(1)
	}
	defer w.Destroy() // после выхода из Run обязательный destroy
	w.SetTitle(windowTitle)
	w.SetSize(*winWidth, *winHeight, webview.HintNone)
	w.Navigate(appURL)

	authLabel := "выкл"
	if webCfg.Auth.Enabled && webCfg.Auth.configured() {
		authLabel = string(webCfg.Auth.Type) + " " + maskSecretForLog(&webCfg)
	}
	fmt.Printf("workplace-desktop: %s  окно %dx%d  (настройки: %s, история: %s, сессии: %s, auth: %s)\n",
		appURL, *winWidth, *winHeight, *configPath, historyLabel(*historyPath), sessionsDir, authLabel)

	// Триггеры выхода: сигнал ОС или падение сервера — закрываем окно
	// (Terminate безопасен из фоновой горутины).
	go func() {
		select {
		case <-ctx.Done(): // Ctrl+C / SIGTERM
			w.Terminate()
		case err := <-serveErr:
			if err != nil && !errors.Is(err, http.ErrServerClosed) {
				fmt.Fprintf(os.Stderr, "workplace-desktop: сервер: %v\n", err)
			}
			w.Terminate()
		}
	}()

	// Блокируем main-поток до закрытия окна (требование GTK/Cocoa).
	w.Run()

	// Окно закрыто — graceful shutdown сервера: активные SSE и сборки
	// получают 5 секунд, затем принудительное закрытие.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		_ = httpSrv.Close() // активные стримы не ждём
	}
	fmt.Fprintln(os.Stderr, "workplace-desktop: остановлен")
}

// newWindow создаёт нативное окно webview. На Linux без GTK3/WebKit2
// библиотека паникует внутри webview.New — перехватываем и возвращаем
// ошибку с подсказкой по зависимостям.
func newWindow(devtools bool) (wv webview.WebView, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("webview: создание окна не удалось (%v); "+
				"Linux: libgtk-3-dev + libwebkit2gtk-4.0-dev, Windows: WebView2 Runtime", r)
		}
	}()
	return webview.New(devtools), nil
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
