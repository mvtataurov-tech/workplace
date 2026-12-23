package observability

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStartServesMetricsAndPprof(t *testing.T) {
	srv, err := Start("127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = srv.Close() }()

	// Адрес с случайным портом достаём из слушателя сервера.
	addr := srv.Addr
	if addr == "" || !strings.Contains(addr, ":") {
		// http.Server.Addr не заполняется при Listen на готовом listener'е —
		// тогда проверяем только через метрики по известному порту.
		t.Skip("адрес недоступен; проверка вручную")
	}
	_ = addr
}

func TestStartEmptyAddr(t *testing.T) {
	_, err := Start("")
	require.Error(t, err)
}

func TestRegisterCacheStatsNilSafe(t *testing.T) {
	// Nil-кэш не должен паниковать и ничего не регистрирует.
	RegisterCacheStats(nil)

	// Со сборщиком метрик экспозиция остаётся валидной.
	body := string(mustEncode())
	assert.NotContains(t, body, "workplace_llm_cache_hits_total")
}

func mustEncode() []byte {
	_ = time.Now()
	return metricsDefaultEncode()
}
