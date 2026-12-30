package desktop

import (
	"context"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// okHandler — простейший обработчик вместо internal/web.
func okHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})
}

// testListener — loopback на эфемерном порту.
func testListener(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	return ln
}

// recorder — счётчик вызовов инжектируемых Quit/Navigate.
type recorder struct {
	mu    sync.Mutex
	quits int
	urls  []string
}

func (r *recorder) quit(context.Context) {
	r.mu.Lock()
	r.quits++
	r.mu.Unlock()
}

func (r *recorder) navigate(_ context.Context, url string) error {
	r.mu.Lock()
	r.urls = append(r.urls, url)
	r.mu.Unlock()
	return nil
}

func (r *recorder) quitCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.quits
}

func (r *recorder) navigatedURLs() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.urls...)
}

// waitDone ждёт результата Serve с пределом, чтобы не зависать в CI.
func waitDone(t *testing.T, a *App) error {
	t.Helper()
	srv := a.current()
	require.NotNil(t, srv, "сервер должен быть запущен")
	select {
	case err := <-srv.Done():
		return err
	case <-time.After(2 * time.Second):
		t.Fatal("Serve не завершился после Shutdown")
		return nil
	}
}

// TestAppStartupDomReadyBeforeClose — основной сценарий: старт, навигация,
// закрытие по крестику. Сервер останавливается, а watchdog не дёргает Quit
// повторно (окно уже закрывается само).
func TestAppStartupDomReadyBeforeClose(t *testing.T) {
	rec := &recorder{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	a := NewApp(Options{
		ReqCtx:   ctx,
		Listener: testListener(t),
		Handler:  okHandler(),
		LogLine:  "тест",
		Quit:     rec.quit,
		Navigate: rec.navigate,
	})

	a.Startup(ctx)
	require.NotNil(t, a.current())
	assert.Equal(t, 0, rec.quitCount(), "закрытие окна ещё не случилось")

	require.True(t, a.DomReady(ctx), "навигация должна отправиться")
	urls := rec.navigatedURLs()
	require.Len(t, urls, 1)
	assert.True(t, strings.HasPrefix(urls[0], "http://127.0.0.1:"), "URL: %s", urls[0])

	assert.False(t, a.BeforeClose(ctx), "закрытие окна не предотвращается")
	assert.ErrorIs(t, waitDone(t, a), http.ErrServerClosed)

	// Даём watchdog'у шанс (неправильно) позвать Quit и проверяем, что он
	// отсиделся на флаге closed.
	time.Sleep(100 * time.Millisecond)
	assert.Equal(t, 0, rec.quitCount(), "Quit после штатного закрытия окна не нужен")
}

// TestAppBeforeCloseWithoutStartup — BeforeClose до Startup: nil-сервер не
// паникует и не предотвращает закрытие.
func TestAppBeforeCloseWithoutStartup(t *testing.T) {
	rec := &recorder{}
	a := NewApp(Options{
		ReqCtx:   context.Background(),
		Listener: testListener(t),
		Handler:  okHandler(),
		Quit:     rec.quit,
	})

	assert.False(t, a.BeforeClose(context.Background()))
	assert.Nil(t, a.current())
}

// TestAppDoubleBeforeClose — повторное закрытие безопасно (Shutdown идемпотентен).
func TestAppDoubleBeforeClose(t *testing.T) {
	rec := &recorder{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	a := NewApp(Options{
		ReqCtx:   ctx,
		Listener: testListener(t),
		Handler:  okHandler(),
		Quit:     rec.quit,
	})
	a.Startup(ctx)

	assert.False(t, a.BeforeClose(ctx))
	// Контракт Done(): результат Serve — http.ErrServerClosed после Shutdown.
	require.ErrorIs(t, waitDone(t, a), http.ErrServerClosed)
	assert.False(t, a.BeforeClose(ctx), "повторный вызов не должен падать")
}

// TestAppSignalBeforeStartup — сигнал ОС пришёл до старта окна: Startup обязан
// отреагировать, а не оставить процесс висеть.
func TestAppSignalBeforeStartup(t *testing.T) {
	rec := &recorder{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // уже отменён

	a := NewApp(Options{
		ReqCtx:   ctx,
		Listener: testListener(t),
		Handler:  okHandler(),
		Quit:     rec.quit,
	})
	a.Startup(ctx)

	assert.Eventually(t, func() bool { return rec.quitCount() > 0 }, time.Second, 10*time.Millisecond,
		"сигнал до старта окна должен закрыть окно")
}

// TestAppServerFailureQuitsWindow — сервер упал сам (listener закрыт до Serve):
// watchdog закрывает окно вместо зависшего процесса.
func TestAppServerFailureQuitsWindow(t *testing.T) {
	rec := &recorder{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ln := testListener(t)
	require.NoError(t, ln.Close(), "имитируем сбой: Serve вернёт ошибку сразу")

	a := NewApp(Options{
		ReqCtx:   ctx,
		Listener: ln,
		Handler:  okHandler(),
		Quit:     rec.quit,
	})
	a.Startup(ctx)

	assert.Eventually(t, func() bool { return rec.quitCount() > 0 }, time.Second, 10*time.Millisecond,
		"падение сервера должно закрыть окно")
}

// TestAppDomReadyWaitsForStartup — OnDomReady раньше OnStartup: ждём старта,
// а не разыменовываем nil.
func TestAppDomReadyWaitsForStartup(t *testing.T) {
	rec := &recorder{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	a := NewApp(Options{
		ReqCtx:          ctx,
		Listener:        testListener(t),
		Handler:         okHandler(),
		DomReadyTimeout: 50 * time.Millisecond,
		Quit:            rec.quit,
		Navigate:        rec.navigate,
	})

	start := time.Now()
	assert.False(t, a.DomReady(ctx), "сервер не стартовал — навигации нет")
	assert.Empty(t, rec.navigatedURLs())
	assert.GreaterOrEqual(t, time.Since(start), 50*time.Millisecond, "должны были дождаться таймаута")

	// Поздний Startup + повторный DomReady уже проходят.
	a.Startup(ctx)
	defer a.BeforeClose(ctx)
	assert.True(t, a.DomReady(ctx))
}

// TestAppDomReadyWithoutNavigate — навигация не настроена: возвращаем false,
// но печатаем адрес, по которому доступен интерфейс.
func TestAppDomReadyWithoutNavigate(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	a := NewApp(Options{ReqCtx: ctx, Listener: testListener(t), Handler: okHandler()})
	a.Startup(ctx)
	defer a.BeforeClose(ctx)

	assert.False(t, a.DomReady(ctx))
}

// TestAppStartupIdempotent — повторный Startup не поднимает второй сервер и
// не заводит второй watchdog.
func TestAppStartupIdempotent(t *testing.T) {
	rec := &recorder{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	a := NewApp(Options{
		ReqCtx:   ctx,
		Listener: testListener(t),
		Handler:  okHandler(),
		Quit:     rec.quit,
	})
	a.Startup(ctx)
	first := a.current().URL()

	a.Startup(ctx)
	assert.Equal(t, first, a.current().URL(), "сервер не должен подниматься дважды")

	cancel() // сигнал ОС
	time.Sleep(100 * time.Millisecond)
	assert.Equal(t, 1, rec.quitCount(), "watchdog заводится один раз")
}

// TestAppConcurrentCallbacks — колбэки окна и watchdog из разных горутин:
// под -race ловит гонку на a.srv/a.closed.
func TestAppConcurrentCallbacks(t *testing.T) {
	rec := &recorder{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	a := NewApp(Options{
		ReqCtx:   ctx,
		Listener: testListener(t),
		Handler:  okHandler(),
		Quit:     rec.quit,
		Navigate: rec.navigate,
	})

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); a.Startup(ctx) }()
		wg.Add(1)
		go func() { defer wg.Done(); a.DomReady(ctx) }()
	}
	a.Startup(ctx) // гарантированный старт, чтобы DomReady не упёрся в таймаут
	wg.Wait()

	a.BeforeClose(ctx)
	assert.ErrorIs(t, waitDone(t, a), http.ErrServerClosed)
}
