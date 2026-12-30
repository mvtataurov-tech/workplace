package llm

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestLoadConfigDefaults — пустой путь: конфиг со значениями по умолчанию (Ollama).
func TestLoadConfigDefaults(t *testing.T) {
	cfg, err := LoadConfig("")
	require.NoError(t, err)

	assert.Equal(t, DefaultEndpoint, cfg.Endpoint)
	assert.Equal(t, DefaultModel, cfg.Model)
	assert.Equal(t, "ollama", cfg.Provider)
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
		"provider": "lmstudio",
		"timeoutSeconds": 30
	}`
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))

	cfg, err := LoadConfig(path)
	require.NoError(t, err)

	assert.Equal(t, "http://localhost:1234/v1", cfg.Endpoint)
	assert.Equal(t, "lm-studio", cfg.APIKey)
	assert.Equal(t, "local-model", cfg.Model)
	assert.Equal(t, "lmstudio", cfg.Provider)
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
	t.Setenv(EnvProvider, "ollama")

	cfg, err := LoadConfig(path)
	require.NoError(t, err)

	assert.Equal(t, "http://localhost:11434/v1", cfg.Endpoint)
	assert.Equal(t, "from-env", cfg.APIKey)
	assert.Equal(t, "llama3", cfg.Model)
	assert.Equal(t, "ollama", cfg.Provider)
}

// TestLoadConfigBadJSON — некорректный JSON возвращает ошибку.
func TestLoadConfigBadJSON(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bad.json")
	require.NoError(t, os.WriteFile(path, []byte("{не json"), 0o644))

	_, err := LoadConfig(path)
	require.Error(t, err)
}

// TestLoadConfigCreatesDefaultFile — отсутствующий файл создаётся со значениями
// по умолчанию (локальный Ollama) и пригоден для повторной загрузки.
func TestLoadConfigCreatesDefaultFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "llm.json")

	cfg, err := LoadConfig(path)
	require.NoError(t, err)

	assert.Equal(t, "http://127.0.0.1:11435/v1", cfg.Endpoint)
	assert.Equal(t, "qwen2.5-coder:1.5b", cfg.Model)
	assert.Equal(t, "ollama", cfg.Provider)
	// Авторегистрация в Ollama: пустой ключ из файла заменён дефолтным.
	assert.Equal(t, DefaultOllamaAPIKey, cfg.APIKey)

	// Файл должен появиться на диске.
	data, err := os.ReadFile(path)
	require.NoError(t, err)

	var onDisk Config
	require.NoError(t, json.Unmarshal(data, &onDisk))
	assert.Equal(t, DefaultEndpoint, onDisk.Endpoint)
	assert.Equal(t, DefaultModel, onDisk.Model)
	assert.Equal(t, "ollama", onDisk.Provider)
	assert.Empty(t, onDisk.APIKey) // пустой ключ не шифруется; авто-ключ на диск не пишется

	// Повторная загрузка читает созданный файл и даёт тот же результат.
	cfg2, err := LoadConfig(path)
	require.NoError(t, err)
	assert.Equal(t, cfg.Endpoint, cfg2.Endpoint)
	assert.Equal(t, cfg.Model, cfg2.Model)
	assert.Equal(t, cfg.Provider, cfg2.Provider)
}

// TestLoadConfigCreatesDefaultFileWhenEmpty — пустой файл (или файл из одних
// пробелов) перезаписывается значениями по умолчанию.
func TestLoadConfigCreatesDefaultFileWhenEmpty(t *testing.T) {
	path := filepath.Join(t.TempDir(), "llm.json")
	require.NoError(t, os.WriteFile(path, []byte("   \n"), 0o644))

	cfg, err := LoadConfig(path)
	require.NoError(t, err)

	assert.Equal(t, DefaultEndpoint, cfg.Endpoint)
	assert.Equal(t, DefaultModel, cfg.Model)
	assert.Equal(t, "ollama", cfg.Provider)

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.NotEmpty(t, strings.TrimSpace(string(data)))
}

// TestLoadConfigOptionalCreatesDefaultFile — LoadConfigOptional тоже создаёт
// дефолтный файл при его отсутствии.
func TestLoadConfigOptionalCreatesDefaultFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "llm.json")

	cfg, err := LoadConfigOptional(path)
	require.NoError(t, err)
	assert.Equal(t, DefaultEndpoint, cfg.Endpoint)

	_, err = os.Stat(path)
	require.NoError(t, err) // файл создан
}

// TestOllamaAutoAPIKey — авторегистрация приложения в Ollama: Ollama не
// проверяет API-ключ, поэтому пустой ключ заменяется DefaultOllamaAPIKey,
// если endpoint указывает на Ollama (порты 11434/11435). Явно заданный ключ
// и чужие endpoint'ы (OpenAI, LM Studio) не затрагиваются.
func TestOllamaAutoAPIKey(t *testing.T) {
	// Детекция Ollama по порту.
	for _, u := range []string{
		"http://localhost:11434/v1", // системная Ollama
		"http://127.0.0.1:11434/v1", // системная Ollama (loopback)
		"http://127.0.0.1:11435/v1", // встроенный движок приложения
		"http://[::1]:11435/v1",     // встроенный движок (IPv6)
		"http://127.0.0.1:11435",    // без /v1 — порт всё равно решает
	} {
		assert.True(t, IsOllamaEndpoint(u), u)
	}
	for _, u := range []string{
		"http://localhost:1234/v1",  // LM Studio
		"https://api.openai.com/v1", // OpenAI
		"http://ollama.local/v1",    // без порта Ollama не опознаётся
		"not a url",                 // мусор
	} {
		assert.False(t, IsOllamaEndpoint(u), u)
	}

	// Пустой ключ + Ollama → подстановка дефолтного.
	cfg := Config{Endpoint: "http://localhost:11434/v1"}.WithDefaults()
	assert.Equal(t, DefaultOllamaAPIKey, cfg.APIKey)

	// Пустой endpoint → дефолтный (встроенный Ollama) → ключ тоже подставится.
	cfg = Config{}.WithDefaults()
	assert.Equal(t, DefaultOllamaAPIKey, cfg.APIKey)

	// Явно заданный ключ важнее авто-подстановки.
	cfg = Config{Endpoint: "http://localhost:11434/v1", APIKey: "sk-real"}.WithDefaults()
	assert.Equal(t, "sk-real", cfg.APIKey)

	// Чужой endpoint — ключ не подставляется.
	cfg = Config{Endpoint: "https://api.openai.com/v1"}.WithDefaults()
	assert.Empty(t, cfg.APIKey)
	cfg = Config{Endpoint: "http://localhost:1234/v1"}.WithDefaults()
	assert.Empty(t, cfg.APIKey)
}
