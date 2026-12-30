package llm

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/crypto"
)

// Имена переменных окружения для конфигурации.
const (
	EnvEndpoint = "WORKPLACE_LLM_ENDPOINT" // базовый URL API
	EnvAPIKey   = "WORKPLACE_LLM_API_KEY"  // ключ API
	EnvModel    = "WORKPLACE_LLM_MODEL"    // модель по умолчанию

	// EnvProvider — метка провайдера: ollama, openai, lmstudio и т.п.
	EnvProvider = "WORKPLACE_LLM_PROVIDER"

	// EnvMaxTokens — лимит токенов ответа (положительное число).
	EnvMaxTokens = "WORKPLACE_LLM_MAX_TOKENS"

	// EnvStreamUsage — «1»/«true»: просить у сервера точное число токенов
	// в конце потока (stream_options.include_usage).
	EnvStreamUsage = "WORKPLACE_LLM_STREAM_USAGE"
)

// Значения конфигурации по умолчанию.
//
// По умолчанию — локальный Ollama: начиная с версии 0.1.30 он отдаёт
// OpenAI-совместимый эндпоинт http://127.0.0.1:11435/v1
// (/v1/chat/completions, /v1/models), ключ API не требуется.
const (
	// DefaultProvider — провайдер по умолчанию.
	DefaultProvider = "ollama"

	// DefaultEndpoint — базовый URL OpenAI-совместимого API (локальный Ollama).
	// Другие примеры: https://api.openai.com/v1, http://localhost:1234/v1
	// (LM Studio), http://localhost:11434/v1 (Ollama на дефолтном порту).
	DefaultEndpoint = "http://127.0.0.1:11435/v1"

	// DefaultModel — модель по умолчанию.
	DefaultModel = "qwen2.5-coder:1.5b"

	// DefaultOllamaAPIKey — ключ для авторегистрации приложения в Ollama.
	// OpenAI-совместимый API Ollama ключ не проверяет, но клиенты и окно
	// настроек ждут непустой API-ключ: WithDefaults подставляет его сам,
	// если endpoint указывает на Ollama (см. IsOllamaEndpoint), а ключ не
	// задан. На диск не пишется — вычисляется при каждом WithDefaults.
	DefaultOllamaAPIKey = "ollama"

	// DefaultTimeout — таймаут HTTP-запросов по умолчанию.
	DefaultTimeout = 60 * time.Second

	// DefaultLLMConfigPath — файл конфигурации LLM, создаваемый со значениями
	// по умолчанию при первом запуске, если его нет (или он пуст).
	DefaultLLMConfigPath = ".workplace/llm.json"
)

// Config — настройки LLM-клиента.
type Config struct {
	// Endpoint — базовый URL OpenAI-совместимого API.
	// Примеры: https://api.openai.com/v1, http://localhost:1234/v1 (LM Studio),
	// http://127.0.0.1:11435/v1 (Ollama, OpenAI-совместимый эндпоинт с 0.1.30).
	Endpoint string `json:"endpoint"`

	// APIKey — ключ API. Для локальных серверов (Ollama, LM Studio) можно
	// оставить пустым: для Ollama (порты 11434/11435) WithDefaults
	// подставляет DefaultOllamaAPIKey автоматически (авторегистрация).
	APIKey string `json:"apiKey"`

	// Model — модель по умолчанию для запросов.
	Model string `json:"model"`

	// Provider — метка провайдера: "ollama", "openai", "lmstudio" и т.п.
	// Информационная: клиент работает с любым OpenAI-совместимым API по URL,
	// поле заполняется автоматически созданным дефолтным конфигом.
	Provider string `json:"provider,omitempty"`

	// MaxTokens — лимит токенов ответа по умолчанию (0 — без ограничения).
	// Используется как запрос к API и как «100 %» прогресс-бара стриминга.
	MaxTokens int `json:"maxTokens,omitempty"`

	// StreamUsage — просить у сервера точную статистику токенов при стриминге.
	StreamUsage bool `json:"streamUsage,omitempty"`

	// SystemPrompt — системная инструкция по умолчанию (пусто — не добавлять).
	SystemPrompt string `json:"systemPrompt,omitempty"`

	// Temperature — температура генерации по умолчанию (nil — по умолчанию API).
	Temperature *float32 `json:"temperature,omitempty"`

	// FallbackModel — запасная модель: на неё переключаемся, если основная
	// недоступна (после исчерпания повторов). Пусто — без запасной.
	FallbackModel string `json:"fallbackModel,omitempty"`

	// Retry — настройки повторов (nil — значения по умолчанию).
	Retry *RetryConfig `json:"retry,omitempty"`

	// Transport — HTTP-транспорт (nil — по умолчанию). Нужен прокси и тестам.
	Transport http.RoundTripper `json:"-"`

	// TimeoutSeconds — таймаут HTTP-запросов в секундах (поле JSON).
	TimeoutSeconds int `json:"timeoutSeconds,omitempty"`

	// Timeout — итоговый таймаут, который использует клиент.
	// Вычисляется из TimeoutSeconds или DefaultTimeout.
	Timeout time.Duration `json:"-"`
}

// DefaultConfig возвращает конфигурацию со значениями по умолчанию:
// локальный Ollama (http://127.0.0.1:11435/v1, qwen2.5-coder:1.5b,
// provider "ollama"; API-ключ подставляется автоматически —
// см. DefaultOllamaAPIKey и IsOllamaEndpoint).
func DefaultConfig() Config {
	return Config{
		Endpoint: DefaultEndpoint,
		Model:    DefaultModel,
		Provider: DefaultProvider,
		Timeout:  DefaultTimeout,
	}
}

// ollamaPorts — порты Ollama: 11434 (системная установка пользователя)
// и 11435 (движок, встроенный в приложение — desktop.DefaultOllamaHost).
var ollamaPorts = map[string]struct{}{"11434": {}, "11435": {}}

// IsOllamaEndpoint сообщает, указывает ли endpoint на Ollama: дефолтный
// порт 11434 (системная установка) или 11435 (встроенный движок).
// Используется для авторегистрации: Ollama не проверяет API-ключ, поэтому
// WithDefaults подставляет DefaultOllamaAPIKey, если ключ не задан.
func IsOllamaEndpoint(endpoint string) bool {
	u, err := url.Parse(endpoint)
	if err != nil {
		return false
	}
	_, ok := ollamaPorts[u.Port()]
	return ok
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
	if c.Provider == "" {
		c.Provider = DefaultProvider
	}
	// Авторегистрация в Ollama: ключ не проверяется сервером, но «ollama»
	// подставляется, чтобы клиент и окно настроек видели готовый ключ.
	// Явно заданный ключ (файл или окружение) всегда важнее.
	if c.APIKey == "" && IsOllamaEndpoint(c.Endpoint) {
		c.APIKey = DefaultOllamaAPIKey
	}
	if c.Timeout <= 0 {
		if c.TimeoutSeconds > 0 {
			c.Timeout = time.Duration(c.TimeoutSeconds) * time.Second
		} else if IsLocalEndpoint(c.Endpoint) {
			c.Timeout = DefaultLocalTimeout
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
// Если файл отсутствует или пуст, он автоматически создаётся со значениями
// по умолчанию (локальный Ollama: http://127.0.0.1:11435/v1,
// qwen2.5-coder:1.5b, provider "ollama"; ключ API для Ollama подставляется
// автоматически) — отсутствие файла больше не ошибка. Некорректный JSON
// по-прежнему ошибка.
//
// Параметры:
//   - path — путь к JSON-файлу; если пуст, читается только окружение.
func LoadConfig(path string) (Config, error) {
	cfg := DefaultConfig()

	// 1. Читаем JSON-файл, если путь указан (отсутствующий/пустой создаётся).
	if path != "" {
		fileCfg, apiKey, err := readConfigFile(path)
		if err != nil {
			return cfg, err
		}

		// Непустые поля файла перекрывают значения по умолчанию.
		if fileCfg.Endpoint != "" {
			cfg.Endpoint = fileCfg.Endpoint
		}
		if apiKey != "" {
			cfg.APIKey = apiKey
		}
		if fileCfg.Model != "" {
			cfg.Model = fileCfg.Model
		}
		if fileCfg.Provider != "" {
			cfg.Provider = fileCfg.Provider
		}
		if fileCfg.MaxTokens > 0 {
			cfg.MaxTokens = fileCfg.MaxTokens
		}
		cfg.StreamUsage = fileCfg.StreamUsage
		cfg.FallbackModel = fileCfg.FallbackModel
		cfg.Retry = fileCfg.Retry
		cfg.SystemPrompt = fileCfg.SystemPrompt
		cfg.Temperature = fileCfg.Temperature
		if fileCfg.TimeoutSeconds > 0 {
			cfg.TimeoutSeconds = fileCfg.TimeoutSeconds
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
	if v := os.Getenv(EnvProvider); v != "" {
		cfg.Provider = strings.ToLower(strings.TrimSpace(v))
	}

	if v := os.Getenv(EnvStreamUsage); v != "" {
		cfg.StreamUsage = parseBool(v)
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

// readConfigFile читает JSON-файл конфигурации: endpoint, model, provider и
// остальные поля + расшифрованный ключ API.
//
// Отсутствующий или пустой (состоящий только из пробелов) файл создаётся
// со значениями по умолчанию (DefaultConfig) и используется как прочитанный;
// ошибка записи на диск не фатальна — дефолты останутся в памяти.
// Возвращает структуру файла и открытый ключ API.
func readConfigFile(path string) (fileCfg Config, apiKey string, err error) {
	data, readErr := os.ReadFile(path)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return fileCfg, apiKey, fmt.Errorf("llm: не удалось прочитать конфиг %q: %w", path, readErr)
	}

	if readErr != nil || len(bytes.TrimSpace(data)) == 0 {
		// Файла нет или он пуст: создаём дефолтный и работаем с дефолтами.
		if wErr := SaveConfig(path, DefaultConfig()); wErr != nil {
			log.Printf("llm: не удалось создать конфиг %q со значениями по умолчанию: %v", path, wErr)
		} else {
			log.Printf("llm: конфиг %q создан со значениями по умолчанию (endpoint=%s, model=%s, provider=%s)",
				path, DefaultEndpoint, DefaultModel, DefaultProvider)
		}
		return DefaultConfig(), "", nil
	}

	if err := json.Unmarshal(data, &fileCfg); err != nil {
		return fileCfg, apiKey, fmt.Errorf("llm: некорректный JSON в %q: %w", path, err)
	}

	// Ключ API в файле хранится зашифрованным; открытые значения
	// (старые файлы) читаются как есть.
	apiKey, err = decryptAPIKey(fileCfg.APIKey)
	if err != nil {
		// Окружение важнее файла: если ключ задан через WORKPLACE_LLM_API_KEY,
		// нерасшифруемый apiKey в файле (чужой мастер-пароль) не должен ронять
		// всю загрузку — предупреждаем и продолжаем.
		if os.Getenv(EnvAPIKey) != "" && errors.Is(err, crypto.ErrDecryptionFailed) {
			log.Printf("llm: apiKey из %q не расшифрован (%v), используем %s", path, err, EnvAPIKey)
		} else {
			return fileCfg, apiKey, err
		}
	}
	return fileCfg, apiKey, nil
}

// parseBool — «1», «true», «yes», «on» (без учёта регистра) дают true.
func parseBool(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// EnvOverrides возвращает JSON-имена полей конфигурации, значения которых
// сейчас задаются переменными окружения (они перекрывают файл, поэтому
// правка этих полей в файле не вступит в силу).
func EnvOverrides() []string {
	var out []string
	for env, field := range map[string]string{
		EnvEndpoint:    "endpoint",
		EnvAPIKey:      "apiKey",
		EnvModel:       "model",
		EnvProvider:    "provider",
		EnvMaxTokens:   "maxTokens",
		EnvStreamUsage: "streamUsage",
	} {
		if os.Getenv(env) != "" {
			out = append(out, field)
		}
	}
	sort.Strings(out)
	return out
}

// Validate проверяет значения настроек; ошибка описывает первое нарушение.
func (c Config) Validate() error {
	if strings.TrimSpace(c.Endpoint) != "" {
		u, err := url.Parse(c.Endpoint)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("endpoint: ожидается URL вида http(s)://host[:port]/v1")
		}
	}
	if c.MaxTokens < 0 {
		return fmt.Errorf("maxTokens: не может быть отрицательным")
	}
	if c.TimeoutSeconds < 0 || c.TimeoutSeconds > 3600 {
		return fmt.Errorf("timeoutSeconds: допустимо 0–3600")
	}
	if c.Retry != nil {
		if err := c.Retry.Validate(); err != nil {
			return fmt.Errorf("retry: %w", err)
		}
	}
	if c.Temperature != nil && (*c.Temperature < 0 || *c.Temperature > 2) {
		return fmt.Errorf("temperature: допустимо 0–2")
	}
	return nil
}

// SaveConfig записывает настройки в JSON-файл (атомарно, права 0600).
// Ключ API шифруется мастер-паролем (см. EnvMasterPassword) и хранится
// в поле apiKey как конверт «enc:v1:…». Каталог создаётся при необходимости.
func SaveConfig(path string, cfg Config) error {
	if path == "" {
		return fmt.Errorf("llm: не указан путь к файлу конфигурации")
	}
	if err := cfg.Validate(); err != nil {
		return fmt.Errorf("llm: %w", err)
	}
	if cfg.TimeoutSeconds == 0 && cfg.Timeout > 0 {
		cfg.TimeoutSeconds = int(cfg.Timeout / time.Second)
	}
	encKey, err := encryptAPIKey(cfg.APIKey)
	if err != nil {
		return err
	}
	cfg.APIKey = encKey
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".llm-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// LoadConfigOptional работает как LoadConfig: отсутствие файла больше не
// ошибка — файл создаётся со значениями по умолчанию (Ollama). Оставлена
// для совместимости с вызывающим кодом.
func LoadConfigOptional(path string) (Config, error) {
	return LoadConfig(path)
}

// ReadFileConfig читает только JSON-файл — без окружения и значений по
// умолчанию. Отсутствующий файл даёт пустой конфиг. Ключ API возвращается
// расшифрованным. Нужен редактору настроек: сохранять в файл можно лишь
// то, что в нём действительно было, иначе значения из окружения (например,
// ключ API) попали бы на диск.
func ReadFileConfig(path string) (Config, error) {
	var cfg Config
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return cfg, nil
	}
	if err != nil {
		return cfg, fmt.Errorf("llm: не удалось прочитать конфиг %q: %w", path, err)
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("llm: некорректный JSON в %q: %w", path, err)
	}
	cfg.APIKey, err = decryptAPIKey(cfg.APIKey)
	if err != nil {
		return cfg, err
	}
	return cfg, nil
}
