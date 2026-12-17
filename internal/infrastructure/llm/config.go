package llm

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Имена переменных окружения для конфигурации.
const (
	EnvEndpoint = "WORKPLACE_LLM_ENDPOINT" // базовый URL API
	EnvAPIKey   = "WORKPLACE_LLM_API_KEY"  // ключ API
	EnvModel    = "WORKPLACE_LLM_MODEL"    // модель по умолчанию

	// EnvMaxTokens — лимит токенов ответа (положительное число).
	EnvMaxTokens = "WORKPLACE_LLM_MAX_TOKENS"
)

// Значения конфигурации по умолчанию.
const (
	DefaultEndpoint = "https://api.openai.com/v1"
	DefaultModel    = "gpt-3.5-turbo"
	DefaultTimeout  = 60 * time.Second
)

// Config — настройки LLM-клиента.
type Config struct {
	// Endpoint — базовый URL OpenAI-совместимого API.
	// Примеры: https://api.openai.com/v1, http://localhost:1234/v1 (LM Studio),
	// http://localhost:11434/v1 (Ollama).
	Endpoint string `json:"endpoint"`

	// APIKey — ключ API. Для локальных серверов можно указать любой
	// непустой ключ или оставить пустым.
	APIKey string `json:"apiKey"`

	// Model — модель по умолчанию для запросов.
	Model string `json:"model"`

	// MaxTokens — лимит токенов ответа по умолчанию (0 — без ограничения).
	// Используется как запрос к API и как «100 %» прогресс-бара стриминга.
	MaxTokens int `json:"maxTokens,omitempty"`

	// TimeoutSeconds — таймаут HTTP-запросов в секундах (поле JSON).
	TimeoutSeconds int `json:"timeoutSeconds,omitempty"`

	// Timeout — итоговый таймаут, который использует клиент.
	// Вычисляется из TimeoutSeconds или DefaultTimeout.
	Timeout time.Duration `json:"-"`
}

// DefaultConfig возвращает конфигурацию со значениями по умолчанию (OpenAI).
func DefaultConfig() Config {
	return Config{
		Endpoint: DefaultEndpoint,
		Model:    DefaultModel,
		Timeout:  DefaultTimeout,
	}
}

// WithDefaults нормализует конфиг, подставляя значения по умолчанию
// для незаполненных полей.
func (c Config) WithDefaults() Config {
	if c.Endpoint == "" {
		c.Endpoint = DefaultEndpoint
	}
	if c.Model == "" {
		c.Model = DefaultModel
	}
	if c.Timeout <= 0 {
		if c.TimeoutSeconds > 0 {
			c.Timeout = time.Duration(c.TimeoutSeconds) * time.Second
		} else {
			c.Timeout = DefaultTimeout
		}
	}
	return c
}

// LoadConfig загружает конфигурацию из JSON-файла и переменных окружения.
//
// Приоритет источников: переменные окружения > JSON-файл > значения по умолчанию.
//
// Параметры:
//   - path — путь к JSON-файлу; если пуст, читается только окружение.
func LoadConfig(path string) (Config, error) {
	cfg := DefaultConfig()

	// 1. Читаем JSON-файл, если путь указан.
	if path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return cfg, fmt.Errorf("llm: не удалось прочитать конфиг %q: %w", path, err)
		}

		var fileCfg Config
		if err := json.Unmarshal(data, &fileCfg); err != nil {
			return cfg, fmt.Errorf("llm: некорректный JSON в %q: %w", path, err)
		}

		// Непустые поля файла перекрывают значения по умолчанию.
		if fileCfg.Endpoint != "" {
			cfg.Endpoint = fileCfg.Endpoint
		}
		if fileCfg.APIKey != "" {
			cfg.APIKey = fileCfg.APIKey
		}
		if fileCfg.Model != "" {
			cfg.Model = fileCfg.Model
		}
		if fileCfg.MaxTokens > 0 {
			cfg.MaxTokens = fileCfg.MaxTokens
		}
		if fileCfg.TimeoutSeconds > 0 {
			cfg.Timeout = time.Duration(fileCfg.TimeoutSeconds) * time.Second
		}
	}

	// 2. Переменные окружения имеют наивысший приоритет.
	if v := os.Getenv(EnvEndpoint); v != "" {
		cfg.Endpoint = v
	}
	if v := os.Getenv(EnvAPIKey); v != "" {
		cfg.APIKey = v
	}
	if v := os.Getenv(EnvModel); v != "" {
		cfg.Model = v
	}

	if v := os.Getenv(EnvMaxTokens); v != "" {
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil || n <= 0 {
			return cfg.WithDefaults(), fmt.Errorf("llm: %s=%q: ожидается положительное число", EnvMaxTokens, v)
		}
		cfg.MaxTokens = n
	}

	return cfg.WithDefaults(), nil
}
