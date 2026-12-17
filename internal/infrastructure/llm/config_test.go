package llm

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestLoadConfigDefaults — пустой путь: конфиг со значениями по умолчанию.
func TestLoadConfigDefaults(t *testing.T) {
	cfg, err := LoadConfig("")
	require.NoError(t, err)

	assert.Equal(t, DefaultEndpoint, cfg.Endpoint)
	assert.Equal(t, DefaultModel, cfg.Model)
	assert.Equal(t, DefaultTimeout, cfg.Timeout)
}

// TestLoadConfigFromFile — загрузка конфигурации из JSON-файла.
func TestLoadConfigFromFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "llm.json")

	content := `{
		"endpoint": "http://localhost:1234/v1",
		"apiKey": "lm-studio",
		"model": "local-model",
		"timeoutSeconds": 30
	}`
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))

	cfg, err := LoadConfig(path)
	require.NoError(t, err)

	assert.Equal(t, "http://localhost:1234/v1", cfg.Endpoint)
	assert.Equal(t, "lm-studio", cfg.APIKey)
	assert.Equal(t, "local-model", cfg.Model)
	assert.Equal(t, 30*time.Second, cfg.Timeout)
}

// TestLoadConfigEnvOverride — переменные окружения перекрывают файл.
func TestLoadConfigEnvOverride(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "llm.json")

	content := `{
		"endpoint": "http://localhost:1234/v1",
		"apiKey": "from-file",
		"model": "file-model"
	}`
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))

	t.Setenv(EnvEndpoint, "http://localhost:11434/v1") // Ollama
	t.Setenv(EnvAPIKey, "from-env")
	t.Setenv(EnvModel, "llama3")

	cfg, err := LoadConfig(path)
	require.NoError(t, err)

	assert.Equal(t, "http://localhost:11434/v1", cfg.Endpoint)
	assert.Equal(t, "from-env", cfg.APIKey)
	assert.Equal(t, "llama3", cfg.Model)
}

// TestLoadConfigBadJSON — некорректный JSON возвращает ошибку.
func TestLoadConfigBadJSON(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bad.json")
	require.NoError(t, os.WriteFile(path, []byte("{не json"), 0o644))

	_, err := LoadConfig(path)
	require.Error(t, err)
}
