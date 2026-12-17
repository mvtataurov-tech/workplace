// Точка входа веб-версии workplace: чат со стримингом ответов (SSE) и
// редактор настроек в браузере.
//
// Запуск:
//
//	go run ./cmd/workplace-web                       # http://127.0.0.1:8080
//	go run ./cmd/workplace-web -addr 127.0.0.1:9000
//	go run ./cmd/workplace-web -config configs/llm-studio.example.json
//
// Настройки, сохранённые в интерфейсе, пишутся в файл -config
// (по умолчанию .workplace/llm.json). История чата хранится в
// .workplace/chat-history.json (флаг -history). Переменные окружения WORKPLACE_LLM_*
// перекрывают файл.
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
	"syscall"
	"time"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
	"github.com/mvtataurov-tech/workplace/internal/web"
)

// defaultConfigPath — файл настроек по умолчанию.
const defaultConfigPath = ".workplace/llm.json"

// defaultHistoryPath — файл истории чата по умолчанию.
const defaultHistoryPath = ".workplace/chat-history.json"

func main() {
	addr := flag.String("addr", "127.0.0.1:8080", "адрес прослушивания (host:port)")
	configPath := flag.String("config", defaultConfigPath, "JSON-файл настроек LLM (его редактирует окно «Настройки»)")
	historyPath := flag.String("history", defaultHistoryPath, "файл истории чата (пустая строка — не сохранять между запусками)")
	allowRemote := flag.Bool("allow-remote", false, "разрешить доступ не с localhost (в интерфейсе нет авторизации!)")
	flag.Parse()

	if !web.IsLoopbackAddr(*addr) && !*allowRemote {
		fmt.Fprintf(os.Stderr, "адрес %q доступен не только с этого компьютера, а авторизации нет.\n"+
			"Используйте 127.0.0.1:порт или добавьте -allow-remote, если понимаете риск.\n", *addr)
		os.Exit(2)
	}

	// Кэш ответов, журнал ошибок и секция llm из .workplace/config.yaml.
	project, warns := llm.OpenDefaultProject()
	defer project.Close()
	for _, w := range warns {
		fmt.Fprintf(os.Stderr, "предупреждение: %v\n", w)
	}

	srv, err := web.New(web.Options{ConfigPath: *configPath, HistoryPath: *historyPath, AllowAnyHost: *allowRemote, Project: project})
	if err != nil {
		fmt.Fprintf(os.Stderr, "ошибка настройки: %v\n", err)
		os.Exit(1)
	}

	httpSrv := &http.Server{
		Addr:              *addr,
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
		// WriteTimeout не задаём: SSE-ответ живёт столько, сколько генерируется.
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Контекст запросов — производный от сигнального: по Ctrl+C активные
	// стримы отменяются и соединения с LLM закрываются.
	httpSrv.BaseContext = func(net.Listener) context.Context { return ctx }

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := httpSrv.Shutdown(shutdownCtx); err != nil {
			_ = httpSrv.Close() // активные стримы не ждём
		}
	}()

	fmt.Printf("workplace-web: http://%s  (настройки: %s, история: %s, остановка: Ctrl+C)\n", *addr, *configPath, historyLabel(*historyPath))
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
