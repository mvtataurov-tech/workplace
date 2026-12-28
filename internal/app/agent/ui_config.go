// AGENT-UI: конфигурация пользовательского интерфейса агента —
// секция agent.ui файла .workplace/config.yaml.
package agent

import (
	"fmt"
	"time"

	"gopkg.in/yaml.v3"
)

// DefaultUIConfigPath — файл конфигурации проекта по умолчанию.
const DefaultUIConfigPath = ".workplace/config.yaml"

// DefaultStreamKeepalive — период keepalive SSE-потока агента.
const DefaultStreamKeepalive = 30 * time.Second

// AgentUITUIConfig — настройки TUI-интерфейса агента.
type AgentUITUIConfig struct {
	ShowThoughts      bool `yaml:"show_thoughts"`      // стримить мысли агента в панель
	ShowToolCalls     bool `yaml:"show_tool_calls"`    // показывать вызовы инструментов
	SoundNotification bool `yaml:"sound_notification"` // звуковой сигнал при завершении
}

// AgentUIWebConfig — настройки веб-интерфейса агента.
type AgentUIWebConfig struct {
	CORSCOrigins    []string      `yaml:"cors_origins"`
	StreamKeepalive time.Duration `yaml:"stream_keepalive"`
}

// AgentUINotificationsConfig — уведомления о завершении сессий.
type AgentUINotificationsConfig struct {
	Enabled    bool   `yaml:"enabled"`
	WebhookURL string `yaml:"webhook_url"` // опционально: Slack/Telegram-шлюз
}

// AgentUIConfig — секция agent.ui конфигурации.
type AgentUIConfig struct {
	TUI           AgentUITUIConfig           `yaml:"tui"`
	Web           AgentUIWebConfig           `yaml:"web"`
	Notifications AgentUINotificationsConfig `yaml:"notifications"`
}

// DefaultAgentUIConfig — значения по умолчанию: мысли и вызовы инструментов
// видны, звук включён, keepalive SSE 30 секунд.
func DefaultAgentUIConfig() AgentUIConfig {
	return AgentUIConfig{
		TUI: AgentUITUIConfig{
			ShowThoughts:      true,
			ShowToolCalls:     true,
			SoundNotification: true,
		},
		Web: AgentUIWebConfig{
			StreamKeepalive: DefaultStreamKeepalive,
		},
		Notifications: AgentUINotificationsConfig{Enabled: true},
	}
}

// withDefaults заполняет нулевые поля значениями по умолчанию.
func (c AgentUIConfig) withDefaults() AgentUIConfig {
	out := c
	if out.Web.StreamKeepalive <= 0 {
		out.Web.StreamKeepalive = DefaultStreamKeepalive
	}
	return out
}

// agentUIFile — секция agent.ui в config.yaml проекта.
type agentUIFile struct {
	Agent struct {
		UI AgentUIConfig `yaml:"ui"`
	} `yaml:"agent"`
}

// LoadAgentUIConfig загружает конфигурацию UI агента из YAML-файла
// (секция agent.ui) и применяет значения по умолчанию.
func LoadAgentUIConfig(path string) (*AgentUIConfig, error) {
	if path == "" {
		path = DefaultUIConfigPath
	}
	data, err := readFileForConfig(path)
	if err != nil {
		return nil, fmt.Errorf("agent: чтение конфигурации UI %s: %w", path, err)
	}
	var f agentUIFile
	if err := yaml.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("agent: разбор конфигурации UI %s: %w", path, err)
	}
	cfg := f.Agent.UI.withDefaults()
	return &cfg, nil
}
