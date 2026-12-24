package metrics

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestObserveEncodesHistogram(t *testing.T) {
	r := NewRegistry()
	r.Observe("workplace_op_duration_seconds", map[string]string{"op": "storage.save"}, 3*time.Millisecond)

	out := string(r.Encode())
	assert.Contains(t, out, `# TYPE workplace_op_duration_seconds histogram`)
	// 3 мс попадает в корзину le="0.005"; кумулятивно там же и +Inf.
	assert.Contains(t, out, `workplace_op_duration_seconds_bucket{le="0.005",op="storage.save"} 1`)
	assert.Contains(t, out, `workplace_op_duration_seconds_bucket{le="+Inf",op="storage.save"} 1`)
	// Мелкие корзины — пустые (кумулятивная сумма всё равно 0).
	assert.Contains(t, out, `workplace_op_duration_seconds_bucket{le="0.001",op="storage.save"} 0`)
	assert.Contains(t, out, "workplace_op_duration_seconds_count{op=\"storage.save\"} 1")
	assert.True(t, strings.Contains(out, "workplace_op_duration_seconds_sum{"))
}

func TestCountersGaugesAndCollectors(t *testing.T) {
	r := NewRegistry()
	r.IncCounter("workplace_errors_total", map[string]string{"op": "git.commit", "kind": "exec"}, 1)
	r.IncCounter("workplace_errors_total", map[string]string{"op": "git.commit", "kind": "exec"}, 2)
	r.AddGauge("workplace_task_sync_inflight", nil, 1)
	r.SetGauge("workplace_sessions_active", map[string]string{"kind": "web"}, 7)
	r.Register(func() []Sample {
		return []Sample{{Name: "workplace_llm_cache_hit_ratio", Value: 0.5}}
	})

	out := string(r.Encode())
	assert.Contains(t, out, `workplace_errors_total{kind="exec",op="git.commit"} 3`)
	assert.Contains(t, out, "workplace_task_sync_inflight 1") // без меток — голое имя
	assert.Contains(t, out, `workplace_sessions_active{kind="web"} 7`)
	assert.Contains(t, out, "workplace_llm_cache_hit_ratio 0.5")
}

func TestLabelEscaping(t *testing.T) {
	r := NewRegistry()
	r.IncCounter("errs", map[string]string{"msg": "a\"b\\c"}, 1)
	out := string(r.Encode())
	assert.Contains(t, out, `errs{msg="a\"b\\c"} 1`)
}

func TestHandlerServesMetrics(t *testing.T) {
	r := NewRegistry()
	ObserveOp("x", time.Millisecond)
	r.Observe("workplace_op_duration_seconds", map[string]string{"op": "x"}, time.Millisecond)

	rec := httptest.NewRecorder()
	r.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	require.Equal(t, 200, rec.Code)
	assert.Contains(t, rec.Body.String(), "workplace_op_duration_seconds")
}

func TestDeterministicOutput(t *testing.T) {
	r := NewRegistry()
	for i := 0; i < 50; i++ {
		r.IncCounter("c", map[string]string{"i": string(rune('a' + i%26))}, 1)
	}
	first := string(r.Encode())
	for i := 0; i < 10; i++ {
		require.Equal(t, first, string(r.Encode()), "экспозиция должна быть детерминированной")
	}
}
