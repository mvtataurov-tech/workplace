package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/app/agent"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// Агент должен обращаться к endpoint из настроек, а не к клиенту по умолчанию.
func TestAgentUsesConfiguredProvider(t *testing.T) {
	var hits atomic.Int32
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{
			"index": 0, "finish_reason": "stop",
			"message": map[string]any{"role": "assistant", "content": "готово"},
		}}})
	}))
	t.Cleanup(model.Close)
	t.Setenv("WORKPLACE_LLM_ENDPOINT", model.URL+"/v1")
	t.Setenv("WORKPLACE_LLM_API_KEY", "k")
	t.Setenv("WORKPLACE_LLM_MODEL", "m")

	svc := NewAgentService(llm.NewLLMClient(llm.Config{Endpoint: "http://127.0.0.1:1", APIKey: "x", Model: "x"}),
		agent.NewToolRegistry(), agent.AgentConfig{})
	srv, err := New(Options{Agent: svc, ConfigPath: filepath.Join(t.TempDir(), "llm.json")})
	require.NoError(t, err)
	svc.SetLLMSource(srv.AgentProvider)
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)

	id := startAgentSession(t, ts, "задача")
	waitForSessionStatus(t, ts, id, "completed")
	assert.Positive(t, hits.Load())
}
