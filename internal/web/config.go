// Конфигурация веб-сервера: секция web в .workplace/config.yaml плюс
// переопределение переменными окружения WORKPLACE_WEB_*.
package web

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// DefaultWebConfigPath — файл конфигурации проекта по умолчанию.
const DefaultWebConfigPath = ".workplace/config.yaml"

// AuthType — тип аутентификации веб-сервера.
type AuthType string

const (
	// AuthAPIKey — ключ в заголовке X-API-Key или Authorization: Bearer .
	AuthAPIKey AuthType = "api_key"
	// AuthBasic — HTTP Basic Auth (Authorization: Basic ...).
	AuthBasic AuthType = "basic"
)

// WebAuthConfig — параметры аутентификации.
type WebAuthConfig struct {
	Enabled  bool     `yaml:"enabled"`
	Type     AuthType `yaml:"type"`
	APIKey   string   `yaml:"api_key"`
	Username string   `yaml:"username"`
	Password string   `yaml:"password"`
}

// WebConfig — настройки веб-сервера (секция web config.yaml).
type WebConfig struct {
	Host           string        `yaml:"host"`
	Port           int           `yaml:"port"`
	Auth           WebAuthConfig `yaml:"auth"`
	SessionTimeout time.Duration `yaml:"session_timeout"`
	RateLimit      int           `yaml:"rate_limit"`
	SessionsDir    string        `yaml:"sessions_dir"`
}

// DefaultWebConfig — значения по умолчанию.
func DefaultWebConfig() WebConfig {
	return WebConfig{
		Host:           "127.0.0.1",
		Port:           8080,
		SessionTimeout: 30 * time.Minute,
		RateLimit:      100,
		SessionsDir:    ".workplace/sessions",
	}
}

// Addr — адрес прослушивания host:port.
func (c WebConfig) Addr() string { return fmt.Sprintf("%s:%d", c.Host, c.Port) }

type webConfigFile struct {
	Web *WebConfig `yaml:"web"`
}

// LoadWebConfig читает конфигурацию веб-сервера. Отсутствие файла — не
// ошибка (дефолты). Нулевые/отрицательные поля заполняются дефолтами.
// Затем применяются переменные окружения WORKPLACE_WEB_*.
func LoadWebConfig(path string) (WebConfig, error) {
	cfg := DefaultWebConfig()
	if path == "" {
		path = DefaultWebConfigPath
	}
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		// Файла нет — дефолты.
	case err != nil:
		return cfg, fmt.Errorf("web: чтение конфигурации %q: %w", path, err)
	default:
		var f webConfigFile
		if err := yaml.Unmarshal(data, &f); err != nil {
			return cfg, fmt.Errorf("web: разбор конфигурации %q: %w", path, err)
		}
		if f.Web != nil {
			mergeWebConfig(&cfg, f.Web)
		}
	}
	applyWebEnvOverrides(&cfg)
	return cfg, nil
}

// mergeWebConfig дополняет cfg значениями из файла (нулевые поля берём
// из дефолтов; auth заполняется построчно).
func mergeWebConfig(cfg *WebConfig, src *WebConfig) {
	def := DefaultWebConfig()
	if strings.TrimSpace(src.Host) != "" {
		cfg.Host = src.Host
	}
	if src.Port > 0 {
		cfg.Port = src.Port
	}
	if src.SessionTimeout > 0 {
		cfg.SessionTimeout = src.SessionTimeout
	} else if cfg.SessionTimeout <= 0 {
		cfg.SessionTimeout = def.SessionTimeout
	}
	if src.RateLimit > 0 {
		cfg.RateLimit = src.RateLimit
	} else if cfg.RateLimit <= 0 {
		cfg.RateLimit = def.RateLimit
	}
	if strings.TrimSpace(src.SessionsDir) != "" {
		cfg.SessionsDir = src.SessionsDir
	}
	if src.Auth.Enabled || src.Auth.Type != "" || src.Auth.APIKey != "" ||
		src.Auth.Username != "" || src.Auth.Password != "" {
		cfg.Auth = src.Auth
	}
	if cfg.Auth.Type == "" {
		cfg.Auth.Type = AuthAPIKey
	}
}

// applyWebEnvOverrides перекрывает конфигурацию переменными окружения:
//
//	WORKPLACE_WEB_HOST, WORKPLACE_WEB_PORT, WORKPLACE_WEB_AUTH_ENABLED,
//	WORKPLACE_WEB_API_KEY, WORKPLACE_WEB_RATE_LIMIT.
func applyWebEnvOverrides(cfg *WebConfig) {
	if v := os.Getenv("WORKPLACE_WEB_HOST"); v != "" {
		cfg.Host = v
	}
	if v := os.Getenv("WORKPLACE_WEB_PORT"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cfg.Port = n
		}
	}
	switch v := strings.ToLower(os.Getenv("WORKPLACE_WEB_AUTH_ENABLED")); v {
	case "1", "true", "yes", "on":
		cfg.Auth.Enabled = true
	case "0", "false", "no", "off":
		cfg.Auth.Enabled = false
	}
	if v := os.Getenv("WORKPLACE_WEB_API_KEY"); v != "" {
		cfg.Auth.APIKey = v
	}
	if v := os.Getenv("WORKPLACE_WEB_RATE_LIMIT"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cfg.RateLimit = n
		}
	}
}
