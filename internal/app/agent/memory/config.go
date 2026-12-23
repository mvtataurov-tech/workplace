package memory

// Значения по умолчанию системы памяти агента.
const (
	DefaultShortTermMaxTokens   = 8000 // бюджет истории сессии в токенах
	DefaultKeepLastMessages     = 10   // сколько последних сообщений не суммаризировать
	DefaultSummarizeThreshold   = 0.8  // суммаризация при заполнении бюджета на 80%
	DefaultLongTermPath         = ".workplace/agent-memory"
	DefaultMaxEntries           = 1000 // максимум записей долгосрочной памяти
	DefaultToolOutputThreshold  = 2000 // порог суммаризации вывода инструмента

	// Лимиты секций контекста при сборке запроса к LLM (AGENT-MEM-07).
	DefaultSystemPromptTokens   = 1000
	DefaultLongTermTokens       = 2000
	DefaultProjectContextTokens = 4000
	DefaultTaskTokens           = 500
)

// ShortTermConfig — параметры краткосрочной памяти (AGENT-MEM-01).
type ShortTermConfig struct {
	MaxTokens          int     `yaml:"max_tokens"`            // бюджет истории в токенах
	KeepLastMessages   int     `yaml:"keep_last_messages"`    // хвост истории без суммаризации
	SummarizeThreshold float64 `yaml:"summarize_threshold"`   // доля бюджета для запуска суммаризации
}

// WithDefaults заполняет незаполненные параметры значениями по умолчанию.
func (c ShortTermConfig) WithDefaults() ShortTermConfig {
	out := c
	if out.MaxTokens <= 0 {
		out.MaxTokens = DefaultShortTermMaxTokens
	}
	if out.KeepLastMessages <= 0 {
		out.KeepLastMessages = DefaultKeepLastMessages
	}
	if out.SummarizeThreshold <= 0 || out.SummarizeThreshold > 1 {
		out.SummarizeThreshold = DefaultSummarizeThreshold
	}
	return out
}

// LongTermConfig — параметры долгосрочной памяти (AGENT-MEM-02).
type LongTermConfig struct {
	Enabled    bool   `yaml:"enabled"`     // подключена ли долгосрочная память
	Type       string `yaml:"type"`        // file | vector
	Path       string `yaml:"path"`        // каталог FileBasedMemory
	MaxEntries int    `yaml:"max_entries"` // лимит записей (eviction старых)

	// Параметры VectorMemory (Type: vector): базовый URL Qdrant и имя коллекции,
	// а также эндпоинт эмбеддингов (OpenAI-совместимый /v1/embeddings).
	URL        string `yaml:"url"`
	Collection string `yaml:"collection"`
	EmbedURL   string `yaml:"embed_url"`
	EmbedModel string `yaml:"embed_model"`
}

// WithDefaults заполняет незаполненные параметры значениями по умолчанию.
func (c LongTermConfig) WithDefaults() LongTermConfig {
	out := c
	if out.Type == "" {
		out.Type = "file"
	}
	if out.Path == "" {
		out.Path = DefaultLongTermPath
	}
	if out.MaxEntries <= 0 {
		out.MaxEntries = DefaultMaxEntries
	}
	return out
}

// ToolOutputSummarizeConfig — суммаризация длинного вывода инструментов (AGENT-MEM-06).
type ToolOutputSummarizeConfig struct {
	Enabled         bool `yaml:"enabled"`
	ThresholdTokens int  `yaml:"threshold_tokens"`
}

// WithDefaults заполняет незаполненные параметры значениями по умолчанию.
func (c ToolOutputSummarizeConfig) WithDefaults() ToolOutputSummarizeConfig {
	out := c
	if out.ThresholdTokens <= 0 {
		out.ThresholdTokens = DefaultToolOutputThreshold
	}
	return out
}

// Config — секция agent.memory в config.yaml.
type Config struct {
	ShortTerm          ShortTermConfig          `yaml:"short_term"`
	LongTerm           LongTermConfig           `yaml:"long_term"`
	AutoExtract        bool                     `yaml:"auto_extract"` // извлечение знаний после attempt_completion (AGENT-MEM-04)
	ToolOutputSummarize ToolOutputSummarizeConfig `yaml:"tool_output_summarize"`

	// Лимиты секций контекста (AGENT-MEM-07); 0 → значения по умолчанию.
	SystemPromptTokens   int `yaml:"system_prompt_tokens"`
	LongTermTokens       int `yaml:"long_term_tokens"`
	ProjectContextTokens int `yaml:"project_context_tokens"`
	TaskTokens           int `yaml:"task_tokens"`
}

// WithDefaults возвращает копию конфигурации с заполненными значениями по умолчанию.
func (c Config) WithDefaults() Config {
	out := c
	out.ShortTerm = out.ShortTerm.WithDefaults()
	out.LongTerm = out.LongTerm.WithDefaults()
	out.ToolOutputSummarize = out.ToolOutputSummarize.WithDefaults()
	if out.SystemPromptTokens <= 0 {
		out.SystemPromptTokens = DefaultSystemPromptTokens
	}
	if out.LongTermTokens <= 0 {
		out.LongTermTokens = DefaultLongTermTokens
	}
	if out.ProjectContextTokens <= 0 {
		out.ProjectContextTokens = DefaultProjectContextTokens
	}
	if out.TaskTokens <= 0 {
		out.TaskTokens = DefaultTaskTokens
	}
	return out
}
