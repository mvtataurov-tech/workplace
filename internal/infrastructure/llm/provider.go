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
	MaxTokens    int      // максимум токенов в ответе (0 — без ограничения)
}

// Response — ответ LLM на запрос.
type Response struct {
	Content          string // текст ответа
	Model            string // модель, выдавшая ответ
	PromptTokens     int    // потраченные токены промпта
	CompletionTokens int    // потраченные токены completions
	FinishReason     string // причина завершения (stop, length и т.п.)
}

// StreamChunk — фрагмент потокового ответа.
type StreamChunk struct {
	Content string // текст фрагмента
	Done    bool   // последний ли это чанк
	Err     error  // ошибка стрима (заполняется вместе с Done при сбое)
}

// LLMProvider — интерфейс провайдера LLM.
// Реализации: OpenAI, LM Studio, Ollama — любой OpenAI-совместимый API.
type LLMProvider interface {
	// Chat отправляет диалог и возвращает полный ответ.
	Chat(ctx context.Context, messages []Message, opts ChatOptions) (*Response, error)

	// Stream отправляет диалог и возвращает канал потоковых фрагментов.
	// Канал закрывается после чанка с Done == true.
	Stream(ctx context.Context, messages []Message, opts ChatOptions) (<-chan StreamChunk, error)
}
