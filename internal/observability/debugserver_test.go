package observability

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStartServesMetricsAndPprof(t *testing.T) {
	srv, err := Start("127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = srv.Shutdown(context.Background()) }()

	base := "http://" + srv.Addr

	resp, err := http.Get(base + "/metrics")
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	assert.Equal(t, http.StatusOK, resp.StatusCode)

	resp2, err := http.Get(base + "/debug/pprof/")
	require.NoError(t, err)
	defer func() { _ = resp2.Body.Close() }()
	assert.Equal(t, http.StatusOK, resp2.StatusCode)
}

func TestStartEmptyAddr(t *testing.T) {
	_, err := Start("")
	require.Error(t, err)
}

func TestRegisterCacheStatsNilSafe(t *testing.T) {
	// Nil-кэш не должен паниковать и ничего не регистрирует.
	RegisterCacheStats(nil)
	_ = metricsDefaultEncode()
}
