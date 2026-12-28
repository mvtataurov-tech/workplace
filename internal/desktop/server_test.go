package desktop

import (
	"context"
	"io"
	"net"
	"net/http"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// startTestServer поднимает сервер на эфемерном порту loopback.
func startTestServer(t *testing.T, ctx context.Context, handler http.Handler) *Server {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	return Start(ctx, ln, handler)
}

// addrOf извлекает host:port из URL сервера.
func addrOf(s *Server) string {
	return strings.TrimSuffix(strings.TrimPrefix(s.URL(), "http://"), "/")
}

func TestStartServeAndShutdown(t *testing.T) {
	baseGoroutines := runtime.NumGoroutine()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	s := startTestServer(t, ctx, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	assert.True(t, strings.HasPrefix(s.URL(), "http://127.0.0.1:"), "URL: %s", s.URL())

	resp, err := http.Get(s.URL())
	require.NoError(t, err)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "ok", string(body))

	require.NoError(t, s.Shutdown(time.Second))
	select {
	case err := <-s.Done():
		assert.ErrorIs(t, err, http.ErrServerClosed)
	case <-time.After(2 * time.Second):
		t.Fatal("Serve не завершился после Shutdown")
	}

	// Порт освобождён: повторный bind успешен.
	ln, err := net.Listen("tcp", addrOf(s))
	require.NoError(t, err)
	require.NoError(t, ln.Close())

	// Повторный Shutdown безопасен.
	require.NoError(t, s.Shutdown(time.Second))

	// Горутины Serve и соединений не текут.
	assert.Eventually(t, func() bool {
		return runtime.NumGoroutine() <= baseGoroutines+2
	}, 2*time.Second, 10*time.Millisecond, "утечка горутин: было %d, стало %d",
		baseGoroutines, runtime.NumGoroutine())
}

func TestShutdownWaitsForActiveRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	started := make(chan struct{})
	s := startTestServer(t, ctx, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		time.Sleep(100 * time.Millisecond) // имитация активного SSE-стрима
		_, _ = w.Write([]byte("done"))
	}))

	type result struct {
		body string
		err  error
	}
	resCh := make(chan result, 1)
	go func() {
		resp, err := http.Get(s.URL())
		if err != nil {
			resCh <- result{err: err}
			return
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		resCh <- result{body: string(body), err: err}
	}()

	<-started
	require.NoError(t, s.Shutdown(2*time.Second))

	res := <-resCh
	require.NoError(t, res.err, "graceful shutdown должен дождаться активный запрос")
	assert.Equal(t, "done", res.body)
}

func TestShutdownForcedOnTimeout(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	started := make(chan struct{})
	handlerDone := make(chan struct{})
	s := startTestServer(t, ctx, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(handlerDone)
		close(started)
		<-r.Context().Done() // «вечный» стрим: завершается только отменой
	}))

	resCh := make(chan error, 1)
	go func() {
		resp, err := http.Get(s.URL())
		if err != nil {
			resCh <- err
			return
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resCh <- resp.Body.Close()
	}()

	// Ждём старта обработчика: запрос должен быть активен к моменту Shutdown.
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("запрос не дошёл до обработчика")
	}

	require.NoError(t, s.Shutdown(50*time.Millisecond))

	select {
	case <-handlerDone:
	case <-time.After(2 * time.Second):
		t.Fatal("принудительное закрытие не отменило контекст активного запроса")
	}
	assert.Error(t, <-resCh, "соединение должно быть закрыто принудительно")
	assert.ErrorIs(t, <-s.Done(), http.ErrServerClosed)
}

func TestBaseContextCancelPropagates(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	started := make(chan struct{})
	handlerDone := make(chan struct{})
	s := startTestServer(t, ctx, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(handlerDone)
		close(started)
		<-r.Context().Done()
	}))

	go func() {
		resp, err := http.Get(s.URL())
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
	}()

	// Ждём старта обработчика, затем отменяем базовый контекст.
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("запрос не дошёл до обработчика")
	}
	cancel()

	select {
	case <-handlerDone:
	case <-time.After(2 * time.Second):
		t.Fatal("отмена базового контекста не дошла до активного запроса")
	}
	require.NoError(t, s.Shutdown(time.Second))
}
