package mcp

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// DefaultTimeout — предел одного обращения ко внешней системе (с повторами
// каждая попытка ограничена им отдельно), чтобы не блокировать интерфейс.
const DefaultTimeout = 5 * time.Second

// Типы аутентификации.
const (
	AuthBasic  = "basic"
	AuthBearer = "bearer"
)

// ServiceConfig — общие настройки внешней системы (секция mcp.<имя>).
type ServiceConfig struct {
	Enabled  bool   `yaml:"enabled"`
	URL      string `yaml:"url"`       // базовый адрес REST API (допускает ${VAR})
	AuthType string `yaml:"auth_type"` // basic | bearer
	Username string `yaml:"username"`  // для basic (допускает ${VAR})
	TokenEnv string `yaml:"token_env"` // имя переменной окружения с токеном
	Timeout  string `yaml:"timeout"`   // например, 5s (по умолчанию 5s)

	// Token — готовое значение токена (для тестов и встраивания);
	// в YAML не читается: секреты хранятся только в окружении.
	Token string `yaml:"-"`
}

// JiraConfig — настройки Jira.
type JiraConfig struct {
	ServiceConfig `yaml:",inline"`
	ProjectKey    string `yaml:"project_key"`
	IssueType     string `yaml:"issue_type"` // по умолчанию Task

	// StatusMap — соответствие статусов трекера (draft, in_progress, done)
	// названиям статусов Jira; недостающие берутся по умолчанию
	// (To Do, In Progress, Done).
	StatusMap map[string]string `yaml:"status_map"`
}

// ConfluenceConfig — настройки Confluence.
type ConfluenceConfig struct {
	ServiceConfig `yaml:",inline"`
	SpaceKey      string `yaml:"space_key"`
}

// Config — секция mcp файла .workplace/config.yaml.
type Config struct {
	Jira       *JiraConfig       `yaml:"jira"`
	Confluence *ConfluenceConfig `yaml:"confluence"`
	Gateway    *GatewayConfig    `yaml:"gateway"`
	Retry      *llm.RetryConfig  `yaml:"retry"` // повторы; по умолчанию как у LLM
}

type configFile struct {
	MCP *Config `yaml:"mcp"`
}

// LoadConfig читает секцию mcp из YAML-файла. Нет файла или секции —
// пустая конфигурация без ошибки.
func LoadConfig(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Config{}, nil
		}
		return Config{}, fmt.Errorf("mcp: чтение %s: %w", path, err)
	}
	var f configFile
	if err := yaml.Unmarshal(data, &f); err != nil {
		return Config{}, fmt.Errorf("mcp: разбор %s: %w", path, err)
	}
	if f.MCP == nil {
		return Config{}, nil
	}
	return *f.MCP, nil
}

// expand подставляет ${VAR} и $VAR из окружения.
func expand(s string) string { return os.ExpandEnv(strings.TrimSpace(s)) }

// resolved — настройки после подстановки окружения и проверки.
type resolved struct {
	baseURL  string
	authType string
	username string
	token    string
	timeout  time.Duration
}

// resolve проверяет настройки и читает токен из окружения. Токен нигде
// не попадает в сообщения об ошибках.
func (c ServiceConfig) resolve(name string) (resolved, error) {
	r := resolved{
		baseURL:  strings.TrimRight(expand(c.URL), "/"),
		authType: strings.ToLower(strings.TrimSpace(c.AuthType)),
		username: expand(c.Username),
		timeout:  DefaultTimeout,
	}
	if r.baseURL == "" {
		return r, fmt.Errorf("mcp: %s: не задан url", name)
	}
	if !strings.HasPrefix(r.baseURL, "http://") && !strings.HasPrefix(r.baseURL, "https://") {
		return r, fmt.Errorf("mcp: %s: url должен начинаться с http:// или https://", name)
	}
	if r.authType == "" {
		r.authType = AuthBasic
		if r.username == "" {
			r.authType = AuthBearer
		}
	}
	switch r.authType {
	case AuthBasic:
		if r.username == "" {
			return r, fmt.Errorf("mcp: %s: для basic нужен username", name)
		}
	case AuthBearer:
	default:
		return r, fmt.Errorf("mcp: %s: неизвестный auth_type %q (basic | bearer)", name, c.AuthType)
	}

	r.token = c.Token
	if r.token == "" {
		env := strings.TrimSpace(c.TokenEnv)
		env = strings.TrimSuffix(strings.TrimPrefix(env, "${"), "}") // допускаем «${JIRA_TOKEN}»
		if env == "" {
			return r, fmt.Errorf("mcp: %s: не задан token_env", name)
		}
		r.token = os.Getenv(env)
		if r.token == "" {
			return r, fmt.Errorf("mcp: %s: переменная окружения %s пуста", name, env)
		}
	}
	if c.Timeout != "" {
		d, err := time.ParseDuration(c.Timeout)
		if err != nil || d <= 0 {
			return r, fmt.Errorf("mcp: %s: некорректный timeout %q", name, c.Timeout)
		}
		r.timeout = d
	}
	return r, nil
}
