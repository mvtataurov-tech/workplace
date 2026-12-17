package web

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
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
