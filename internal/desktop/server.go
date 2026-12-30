// Package desktop — жизненный цикл локального HTTP-сервера десктопного
// окна: запуск на готовом listener и graceful shutdown при закрытии окна.
// От GUI-библиотек не зависит — тестируется с -race на любой ОС.
package desktop

import (
	"context"
	"net"
	"net/http"
	"sync"
	"time"
)

// Server — HTTP-сервер десктопного приложения.
type Server struct {
	httpSrv *http.Server
	url     string

	mu      sync.Mutex
	err     error         // результат Serve (под mu)
	stopped chan struct{} // закрыт, когда Serve завершился
}

// Start запускает handler на listener ln в фоновой горутине. ln создаёт
// вызывающий: ошибку bind видно до открытия окна, а при порте 0 ОС сразу
// отдаёт свободный порт. ctx — базовый контекст запросов: его отмена
// (Ctrl+C/SIGTERM) отменяет активные SSE-стримы и сборки.
func Start(ctx context.Context, ln net.Listener, handler http.Handler) *Server {
	s := &Server{
		httpSrv: &http.Server{
			Handler:           handler,
			ReadHeaderTimeout: 10 * time.Second,
			// WriteTimeout не задаём: SSE-ответ живёт столько, сколько генерируется.
			BaseContext: func(net.Listener) context.Context { return ctx },
		},
		url:     listenURL(ln.Addr()),
		stopped: make(chan struct{}),
	}
	go func() {
		err := s.httpSrv.Serve(ln)
		s.mu.Lock()
		s.err = err
		s.mu.Unlock()
		close(s.stopped)
	}()
	return s
}

// URL — адрес интерфейса для навигации окна (http://host:port/).
func (s *Server) URL() string { return s.url }

// Done — результат Serve: http.ErrServerClosed после Shutdown либо
// неожиданная ошибка. На каждый вызов возвращается новый буферизованный
// канал: результат читают и watchdog App, и тесты, а общий канал с единственным
// значением отдавали бы его первому пришедшему читателю, и второй (watchdog
// либо waitDone) висел бы до таймаута.
func (s *Server) Done() <-chan error {
	out := make(chan error, 1)
	go func() {
		<-s.stopped
		s.mu.Lock()
		err := s.err
		s.mu.Unlock()
		out <- err
	}()
	return out
}

// Shutdown — graceful остановка: активные запросы получают timeout,
// затем принудительное закрытие. Повторный вызов безопасен.
func (s *Server) Shutdown(timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := s.httpSrv.Shutdown(ctx); err != nil {
		return s.httpSrv.Close()
	}
	return nil
}

// listenURL — http-URL по адресу listener; wildcard-хост (0.0.0.0, ::)
// заменяется на 127.0.0.1, чтобы навигация окна работала локально.
func listenURL(addr net.Addr) string {
	host, port, err := net.SplitHostPort(addr.String())
	if err != nil {
		return "http://" + addr.String() + "/"
	}
	switch host {
	case "", "0.0.0.0", "::", "[::]":
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port) + "/"
}
