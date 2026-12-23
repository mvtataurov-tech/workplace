// Package observability — отладка и метрики рантайма workplace:
// HTTP-сервер с pprof-эндпоинтами (/debug/pprof/) и экспозицией метрик
// Prometheus (/metrics), а также коллекторы динамических гейджей.
//
// Включение (TUI и web):
//
//	go run ./cmd/workplace -debug-addr 127.0.0.1:6060
//	WORKPLACE_DEBUG_ADDR=127.0.0.1:6060 go run ./cmd/workplace-web
package observability

import (
	"fmt"
	"net"
	"net/http"
	_ "net/http/pprof" // регистрация pprof-хендлеров на http.DefaultServeMux
	"time"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
	"github.com/mvtataurov-tech/workplace/internal/pkg/metrics"
)

// EnvDebugAddr — переменная окружения с адресом debug-сервера.
const EnvDebugAddr = "WORKPLACE_DEBUG_ADDR"

// Start запускает debug-сервер на addr: /debug/pprof/* (net/http/pprof)
// и /metrics (текстовая экспозиция metrics.Default). Сервер не блокирует:
// слушает в горутине; остановка — Shutdown возвращённого *http.Server.
func Start(addr string) (*http.Server, error) {
	if addr == "" {
		return nil, fmt.Errorf("observability: пустой адрес debug-сервера")
	}

	mux := http.NewServeMux()
	mux.Handle("/debug/pprof/", http.DefaultServeMux)
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_, _ = w.Write(metrics.Default.Encode())
	})

	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("observability: прослушивание %s: %w", addr, err)
	}
	srv.Addr = ln.Addr().String()
	go func() { _ = srv.Serve(ln) }()
	return srv, nil
}

// RegisterCacheStats подключает к коллектору метрик статистику LLM-кэша:
// попадания/промахи, hit ratio, число записей и размер. Nil-кэш игнорируется.
// Вызывается при старте приложения после создания кэша.
func RegisterCacheStats(cache *llm.Cache) {
	if cache == nil {
		return
	}
	metrics.Default.Register(func() []metrics.Sample {
		s := cache.Stats()
		return []metrics.Sample{
			{Name: "workplace_llm_cache_hits_total", Value: float64(s.Hits)},
			{Name: "workplace_llm_cache_misses_total", Value: float64(s.Misses)},
			{Name: "workplace_llm_cache_tokens_saved_total", Value: float64(s.TokensSaved)},
			{Name: "workplace_llm_cache_hit_ratio", Value: s.HitRatio()},
			{Name: "workplace_llm_cache_entries", Value: float64(s.Entries)},
			{Name: "workplace_llm_cache_size_bytes", Value: float64(s.SizeBytes)},
		}
	})
}
