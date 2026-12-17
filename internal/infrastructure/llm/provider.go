// Package llm предоставляет клиент для работы с LLM через
// OpenAI-совместимый API: OpenAI, LM Studio, Ollama и другие.
package llm

import "context"

// Message — сообщение чата.
type Message struct {
	Role    string `json:"role"`    // роль: system, user или assistant
	Content string `json:"content"` // текст сообщения
}

// ChatOptions — опции запроса к LLM.
type ChatOptions struct {
	Model        string   // модель; пусто — берётся из Config.Model
	SystemPrompt string   // системная инструкция (добавляется первой)
	Temperature  *float32 // температура генерации (nil — дефолт API)
	MaxTokens    int      // максимум токенов в ответе (0 — из Config.MaxTokens, иначе без ограничения)

	// StreamUsage просит сервер прислать точную статистику токенов в конце
	// потока (stream_options.include_usage). Выключено по умолчанию: часть
	// OpenAI-совместимых серверов не принимает этот параметр.
	StreamUsage bool

	// CacheTags — этапы/артефакты, от которых зависит ответ: при изменении
	// артефакта записи с этим тегом (и следующих по цепочке) инвалидируются.
	CacheTags []string

	// NoCache — не читать ответ из кэша (новый ответ всё равно запишется):
	// нужен для «повторить», когда пользователь хочет другой ответ.
	NoCache bool

	// OnEvent получает уведомления о повторах, ожидании лимита, обрезке
	// контекста и смене модели (вызывается из горутины запроса).
	OnEvent func(Event)
}

// Usage — статистика токенов, которую сообщает сервер.
type Usage struct {
	PromptTokens     int // токены промпта
	CompletionTokens int // токены сгенерированного ответа
}

// Response — ответ LLM на запрос.
type Response struct {
	Content          string // текст ответа
	Model            string // модель, выдавшая ответ
	PromptTokens     int    // потраченные токены промпта
	CompletionTokens int    // потраченные токены completions
	FinishReason     string // причина завершения (stop, length и т.п.)
	Cached           bool   // ответ взят из кэша (токены не тратились)
	Reasoning        string // рассуждения модели (не входят в Content и в кэш)
}

// StreamChunk — фрагмент потокового ответа.
//
// Фрагмент с текстом несёт Content; фрагмент со статистикой — только Usage
// (приходит перед завершающим чанком, если включён ChatOptions.StreamUsage
// и сервер её поддерживает).
type StreamChunk struct {
	Content string // текст фрагмента
	Done    bool   // последний ли это чанк
	Err     error  // ошибка стрима (заполняется вместе с Done при сбое)
	Usage   *Usage // точная статистика токенов (nil, если сервер её не прислал)
	Cached  bool   // фрагмент из кэша (ответ целиком приходит одним чанком)

	// Reasoning — фрагмент рассуждений модели (reasoning_content или текст в
	// тегах <think>). В Content и в историю чата он не попадает.
	Reasoning string
	// FinishReason — причина завершения; заполняется в завершающем чанке.
	FinishReason string
}

// LLMProvider — интерфейс провайдера LLM.
// Реализации: OpenAI, LM Studio, Ollama — любой OpenAI-совместимый API.
type LLMProvider interface {
	// Chat отправляет диалог и возвращает полный ответ.
	Chat(ctx context.Context, messages []Message, opts ChatOptions) (*Response, error)

	// Stream отправляет диалог и возвращает канал потоковых фрагментов.
	// Канал закрывается после чанка с Done == true. Отмена ctx прерывает
	// запрос и закрывает соединение; после отмены завершающий чанк может
	// не прийти — закрытый канал означает конец потока.
	Stream(ctx context.Context, messages []Message, opts ChatOptions) (<-chan StreamChunk, error)
}
