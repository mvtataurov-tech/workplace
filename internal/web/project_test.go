package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

func newProjectEnv(t *testing.T, yaml string) *env {
	t.Helper()
	for _, k := range []string{llm.EnvEndpoint, llm.EnvAPIKey, llm.EnvModel, llm.EnvMaxTokens, llm.EnvStreamUsage} {
		t.Setenv(k, "")
	}
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(cfgPath, []byte(yaml), 0o600))
	f := &fakeLLM{chunks: []llm.StreamChunk{{Content: "x"}, {Done: true}}}
	path := filepath.Join(dir, "llm.json")
	s, err := New(Options{
		ConfigPath:  path,
		Project:     &llm.Project{ConfigPath: cfgPath},
		NewProvider: func(llm.Config) llm.LLMProvider { return f },
	})
	require.NoError(t, err)
	ts := httptest.NewServer(s)
	t.Cleanup(ts.Close)
	return &env{srv: s, ts: ts, llm: f, path: path}
}

func TestProjectModelShownAndLocked(t *testing.T) {
	e := newProjectEnv(t, "llm:\n  model: yaml-model\n  fallback_model: backup\n")

	_, body := e.do(t, "GET", "/api/state", "")
	assert.Contains(t, body, `"model":"yaml-model"`, "в состоянии — реальная модель из config.yaml")

	_, body = e.do(t, "GET", "/api/settings", "")
	var dto settingsDTO
	require.NoError(t, json.Unmarshal([]byte(body), &dto))
	assert.Equal(t, "yaml-model", dto.Model)
	assert.Equal(t, "backup", dto.FallbackModel)
	assert.Equal(t, []string{"model"}, dto.ProjectOverrides)

	// Сохранение настроек не переписывает модель в JSON значением из формы.
	_, _ = e.do(t, "PUT", "/api/settings", `{"endpoint":"http://x/v1","model":"typed","maxTokens":100,"timeoutSeconds":30}`)
	data, err := os.ReadFile(e.path)
	require.NoError(t, err)
	assert.NotContains(t, string(data), "typed")
	_, body = e.do(t, "GET", "/api/state", "")
	assert.Contains(t, body, `"model":"yaml-model"`)
}

func TestNoProjectOverrideWithoutYAMLModel(t *testing.T) {
	e := newProjectEnv(t, "cache:\n  ttl: 1h\n")
	_, body := e.do(t, "GET", "/api/settings", "")
	assert.Contains(t, body, `"projectOverrides":[]`)
}

func TestConnectionTestBypassesCache(t *testing.T) {
	f := &fakeLLM{}
	e := newEnv(t, f)
	_, _ = e.do(t, "POST", "/api/settings/test", `{"endpoint":"http://x/v1","model":"m"}`)
	f.mu.Lock()
	defer f.mu.Unlock()
	assert.True(t, f.chatOpts.NoCache, "кэшированный ping дал бы ложный успех")
}

func TestChatStreamsReasoningSeparately(t *testing.T) {
	f := &fakeLLM{chunks: []llm.StreamChunk{
		{Reasoning: "думаю"}, {Content: "Ответ"}, {Done: true, FinishReason: "length"},
	}}
	e := newEnv(t, f)

	_, body := e.do(t, "POST", "/api/chat", `{"message":"hi"}`)
	evs := readSSE(t, strings.NewReader(body))
	assert.Equal(t, []string{"start", "reasoning", "token", "done"}, names(evs))
	assert.Equal(t, "думаю", evs[1].Data["t"])
	assert.Equal(t, "length", evs[3].Data["finish"], "кнопка «Продолжить» опирается на finish")

	_, state := e.do(t, "GET", "/api/state", "")
	assert.Contains(t, state, "Ответ")
	assert.NotContains(t, state, "думаю", "рассуждения не попадают в историю модели")
}

type modelsLLM struct {
	fakeLLM
	ids []string
	err error
}

func (m *modelsLLM) ListModels(context.Context) ([]string, error) { return m.ids, m.err }

func TestModelsEndpoint(t *testing.T) {
	for _, k := range []string{llm.EnvEndpoint, llm.EnvAPIKey, llm.EnvModel, llm.EnvMaxTokens, llm.EnvStreamUsage} {
		t.Setenv(k, "")
	}
	p := &modelsLLM{ids: []string{"llama-3", "qwen3-8b"}}
	s, err := New(Options{
		ConfigPath:  filepath.Join(t.TempDir(), "llm.json"),
		NewProvider: func(llm.Config) llm.LLMProvider { return p },
	})
	require.NoError(t, err)
	ts := httptest.NewServer(s)
	t.Cleanup(ts.Close)
	e := &env{srv: s, ts: ts, llm: &p.fakeLLM}

	_, body := e.do(t, "POST", "/api/models", `{"endpoint":"http://localhost:1234/v1"}`)
	assert.Contains(t, body, `"ok":true`)
	assert.Contains(t, body, `"llama-3","qwen3-8b"`)

	r, _ := e.do(t, "POST", "/api/models", `{"endpoint":"nope"}`)
	assert.Equal(t, http.StatusUnprocessableEntity, r.StatusCode)

	p.err = errors.New("connection refused")
	_, body = e.do(t, "POST", "/api/models", `{"endpoint":"http://localhost:1234/v1"}`)
	assert.Contains(t, body, `"ok":false`)
	assert.Contains(t, body, "connection refused")

	// Провайдер без ListModels (обычный fakeLLM) — понятный ответ, а не паника.
	e2 := newEnv(t, &fakeLLM{})
	_, body = e2.do(t, "POST", "/api/models", `{"endpoint":"http://localhost:1234/v1"}`)
	assert.Contains(t, body, `"ok":false`)
}
