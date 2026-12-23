package agent

import (
	"fmt"
	"os"

	"gopkg.in/yaml.v3"

	"github.com/mvtataurov-tech/workplace/internal/app/agent/memory"
)

// Значения AgentConfig по умолчанию.
const (
	DefaultMaxIterations    = 20 // максимум шагов ReAct-цикла за один Run
	DefaultMaxTokensPerStep = 4000
	DefaultTemperature      = 0.2
	DefaultMaxContextBytes  = 256 * 1024 // порог суммаризации истории
)

// AgentConfig — конфигурация агента.
type AgentConfig struct {
	Model            string   `yaml:"model"`              // модель LLM (пусто — из Config провайдера)
	MaxIterations    int      `yaml:"max_iterations"`     // лимит шагов ReAct-цикла
	MaxTokensPerStep int      `yaml:"max_tokens_per_step"`
	Temperature      float64  `yaml:"temperature"`
	SystemPrompt     string   `yaml:"system_prompt"`     // пустой — DefaultSystemPrompt (шаблон)
	ProjectName      string   `yaml:"project_name"`      // подстановка в шаблон промпта
	Language         string   `yaml:"language"`          // язык ответов (ru/en)
	MaxContextBytes  int      `yaml:"max_context_bytes"` // порог суммаризации истории

	// AllowedCommands — whitelist базовых команд инструмента shell_exec
	// (первое слово командной строки). Пустой список — разрешены все команды.
	AllowedCommands []string `yaml:"allowed_commands"`

	// AllowedMCPServers — whitelist MCP-серверов инструмента mcp_call
	// (имена клиентов из секции mcp config.yaml, например «gateway»).
	// Пустой список — разрешены все настроенные серверы.
	AllowedMCPServers []string `yaml:"allowed_mcp_servers"`

	// Security — политика безопасности агента (AGENT-SEC-02): уровень риска
	// автоподтверждения, whitelist/blacklist команд, заблокированные пути и
	// лимиты. Загружается из секции agent.security того же config.yaml.
	Security SecurityPolicy `yaml:"security"`

	// Memory — система памяти агента (AGENT-MEM-01…07): краткосрочная память
	// с суммаризацией, долгосрочная память, автоизвлечение знаний и лимиты
	// секций контекста. Загружается из секции agent.memory.
	Memory memory.Config `yaml:"memory"`
}

// withDefaults возвращает копию конфигурации с заполненными значениями по умолчанию.
func (c AgentConfig) withDefaults() AgentConfig {
	out := c
	if out.MaxIterations <= 0 {
		out.MaxIterations = DefaultMaxIterations
	}
	if out.MaxTokensPerStep <= 0 {
		out.MaxTokensPerStep = DefaultMaxTokensPerStep
	}
	if out.Temperature <= 0 {
		out.Temperature = DefaultTemperature
	}
	if out.MaxContextBytes <= 0 {
		out.MaxContextBytes = DefaultMaxContextBytes
	}
	out.Memory = out.Memory.WithDefaults()
	return out
}

// SecurityPolicyWithDefaults возвращает нормализованную политику безопасности
// конфигурации (значения по умолчанию для незаполненных полей).
func (c AgentConfig) SecurityPolicyWithDefaults() SecurityPolicy {
	return c.Security.withDefaults()
}

// agentYAML — секция «agent» в config.yaml проекта.
type agentYAML struct {
	Agent AgentConfig `yaml:"agent"`
}

// LoadAgentConfig загружает конфигурацию агента из YAML-файла
// (секция agent) и применяет значения по умолчанию.
func LoadAgentConfig(path string) (*AgentConfig, error) {
	data, err := readFileForConfig(path)
	if err != nil {
		return nil, fmt.Errorf("agent: чтение конфигурации %s: %w", path, err)
	}
	var f agentYAML
	if err := yaml.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("agent: разбор конфигурации %s: %w", path, err)
	}
	cfg := f.Agent.withDefaults()
	return &cfg, nil
}

// readFileForConfig читает файл конфигурации проекта (общий хелпер для
// LoadAgentConfig и LoadSecurityPolicy).
func readFileForConfig(path string) ([]byte, error) {
	return os.ReadFile(path)
}
