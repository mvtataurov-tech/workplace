// app.go — связывает колбэки окна Wails с жизненным циклом HTTP-сервера.
//
// Вынесено из cmd/workplace-desktop/main.go намеренно: тип не зависит от
// GUI (Quit и Navigate инжектируются), поэтому гонки между колбэками окна,
// watchdog-горутиной и закрытием проверяются обычным go test -race на любой
// ОС, без WebView2/WebKitGTK. Точка входа остаётся тонкой обвязкой.
package desktop

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"sync"
	"time"
)

const (
	// DefaultShutdownTimeout — grace period активным SSE-стримам и сборкам
	// при остановке сервера.
	DefaultShutdownTimeout = 5 * time.Second

	// WindowShutdownTimeout — потолок grace именно при закрытии окна: OnBeforeClose
	// вызывается из GUI-потока, и ожидание дольше пары секунд пользователь видит
	// как зависшее окно. На сигнальный путь (Ctrl+C/SIGTERM) это не влияет: там
	// активные запросы отменяются отменой базового контекста сразу.
	WindowShutdownTimeout = 2 * time.Second

	// DefaultDomReadyWaitTimeout — сколько OnDomReady ждёт старта сервера, если
	// колбэк оказался раньше OnStartup (порядок гарантией Wails не объявлен).
	DefaultDomReadyWaitTimeout = 3 * time.Second
)

// Options — зависимости App. Quit и Navigate приходят из main (runtime.Quit и
// runtime.WindowExecJS): без них пакет не тянет wails runtime и его тесты
// собираются там, где нет WebKit.
type Options struct {
	// ReqCtx — сигнальный контекст: его отмена рвёт активные SSE-стримы и сборки.
	ReqCtx context.Context
	// Listener — уже забинденный listener (порт 0 разгадан до создания окна).
	Listener net.Listener
	// Handler — веб-сервер internal/web.
	Handler http.Handler
	// LogLine — хвост стартового лога (настройки, пути, auth).
	LogLine string

	// ShutdownTimeout — grace остановки сервера (0 — DefaultShutdownTimeout).
	ShutdownTimeout time.Duration
	// DomReadyTimeout — предел ожидания старта в OnDomReady (0 — дефолт).
	DomReadyTimeout time.Duration

	// Quit закрывает окно (runtime.Quit). nil — выход только по сигналу ОС.
	Quit func(ctx context.Context)
	// Navigate переводит окно на URL локального сервера. nil — остаётся заглушка.
	Navigate func(ctx context.Context, url string) error
}

// App — состояние окна: сервер, колбэки и watchdog выхода.
type App struct {
	reqCtx          context.Context
	ln              net.Listener
	handler         http.Handler
	logLine         string
	shutdownTimeout time.Duration
	domReadyTimeout time.Duration
	quit            func(ctx context.Context)
	navigate        func(ctx context.Context, url string) error

	mu      sync.Mutex
	srv     *Server
	closed  bool // окно закрывается — watchdog уже не нужен
	started chan struct{}

	startOnce   sync.Once
	quitWarnOne sync.Once
}

// NewApp готовит App; колбэки окна вызываются из main.
func NewApp(o Options) *App {
	if o.ReqCtx == nil {
		o.ReqCtx = context.Background()
	}
	if o.ShutdownTimeout <= 0 {
		o.ShutdownTimeout = DefaultShutdownTimeout
	}
	if o.DomReadyTimeout <= 0 {
		o.DomReadyTimeout = DefaultDomReadyWaitTimeout
	}
	return &App{
		reqCtx:          o.ReqCtx,
		ln:              o.Listener,
		handler:         o.Handler,
		logLine:         o.LogLine,
		shutdownTimeout: o.ShutdownTimeout,
		domReadyTimeout: o.DomReadyTimeout,
		quit:            o.Quit,
		navigate:        o.Navigate,
		started:         make(chan struct{}),
	}
}

// Startup — OnStartup: запускает сервер, печатает стартовый лог и заводит
// watchdog выхода (сигнал ОС или неожиданная остановка сервера).
// Повторный вызов безопасен: сервер и watchdog создаются один раз.
func (a *App) Startup(ctx context.Context) {
	a.startOnce.Do(func() {
		srv := Start(a.reqCtx, a.ln, a.handler)

		a.mu.Lock()
		a.srv = srv
		a.mu.Unlock()

		fmt.Printf("workplace-desktop: %s  %s\n", srv.URL(), a.logLine)
		close(a.started)

		go func() {
			select {
			case <-a.reqCtx.Done(): // Ctrl+C / SIGTERM
			case err := <-srv.Done():
				if err != nil && !errors.Is(err, http.ErrServerClosed) {
					fmt.Fprintf(os.Stderr, "workplace-desktop: сервер: %v\n", err)
				}
			}
			// После штатного закрытия окна окно уже уходит само.
			a.mu.Lock()
			closed := a.closed
			a.mu.Unlock()
			if closed {
				return
			}
			a.requestQuit(ctx)
		}()
	})

	// Сигнал мог прийти ещё до старта окна — не оставляем его без реакции.
	if a.reqCtx.Err() != nil {
		a.requestQuit(ctx)
	}
}

// DomReady — OnDomReady: переводит окно-заглушку на локальный сервер. Прямая
// навигация (а не прокси через AssetServer) сохраняет origin http://, поэтому
// SSE и WebSocket фронтенда работают без изменений.
//
// Возвращает true, если навигация отправлена: srv может ещё не быть (колбэк
// раньше OnStartup), поэтому ждём старта с таймаутом вместо nil-разыменования.
func (a *App) DomReady(ctx context.Context) bool {
	select {
	case <-a.started:
	case <-time.After(a.domReadyTimeout):
		fmt.Fprintf(os.Stderr, "workplace-desktop: сервер не стартовал за %s — окно осталось на заглушке\n", a.domReadyTimeout)
		return false
	}

	srv := a.current()
	if srv == nil {
		fmt.Fprintln(os.Stderr, "workplace-desktop: нет сервера для навигации — окно осталось на заглушке")
		return false
	}
	url := srv.URL()

	if a.navigate == nil {
		fmt.Fprintf(os.Stderr, "workplace-desktop: навигация не настроена, интерфейс доступен по %s\n", url)
		return false
	}
	// Ошибка JS-навигации раньше означала молчаливую заглушку в окне.
	if err := a.navigate(ctx, url); err != nil {
		fmt.Fprintf(os.Stderr, "workplace-desktop: не удалось открыть %s: %v (окно осталось на заглушке)\n", url, err)
		return false
	}
	fmt.Printf("workplace-desktop: окно → %s\n", url)
	return true
}

// BeforeClose — OnBeforeClose: graceful shutdown при закрытии окна. Возврат
// false — закрытие не предотвращается.
func (a *App) BeforeClose(context.Context) bool {
	a.mu.Lock()
	srv := a.srv
	if srv != nil {
		a.closed = true // окно уходит само, watchdog не нужен
	}
	a.mu.Unlock()

	if srv == nil {
		return false // сервер не стартовал — останавливать нечего
	}

	grace := a.shutdownTimeout
	if grace > WindowShutdownTimeout {
		grace = WindowShutdownTimeout
	}
	if err := srv.Shutdown(grace); err != nil {
		fmt.Fprintf(os.Stderr, "workplace-desktop: остановка сервера: %v\n", err)
	}
	return false
}

// current — текущий сервер под мьютексом (nil до Startup).
func (a *App) current() *Server {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.srv
}

// requestQuit закрывает окно; при отсутствии Quit предупреждает один раз.
func (a *App) requestQuit(ctx context.Context) {
	if a.quit == nil {
		a.quitWarnOne.Do(func() {
			fmt.Fprintln(os.Stderr, "workplace-desktop: сервер остановлен, но закрытие окна не настроено")
		})
		return
	}
	a.quit(ctx)
}
