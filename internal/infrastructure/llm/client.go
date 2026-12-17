package llm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"

	openai "github.com/sashabaranov/go-openai"
)

// Классифицированные ошибки клиента.
var (
	// ErrTimeout — истёк таймаут запроса (контекст или HTTP-клиент).
	ErrTimeout = errors.New("llm: таймаут запроса")

	// ErrNetwork — сетевая ошибка (соединение, DNS и т.п.).
	ErrNetwork = errors.New("llm: сетевая ошибка")
)

// LLMClient — реализация LLMProvider поверх go-openai.
// Подходит для любого OpenAI-совместимого API (OpenAI, LM Studio, Ollama).
type LLMClient struct {
	config Config
	client *openai.Client
}

// Проверка реализации интерфейса на этапе компиляции.
var _ LLMProvider = (*LLMClient)(nil)

// NewLLMClient создаёт клиент с указанной конфигурацией.
func NewLLMClient(config Config) *LLMClient {
	cfg := config.WithDefaults()

	openaiCfg := openai.DefaultConfig(cfg.APIKey)
	openaiCfg.BaseURL = cfg.Endpoint // endpoint для LM Studio / Ollama

	// HTTP-клиент с общим таймаутом на запрос.
	openaiCfg.HTTPClient = &http.Client{Timeout: cfg.Timeout}

	return &LLMClient{
		config: cfg,
		client: openai.NewClientWithConfig(openaiCfg),
	}
}

// Config возвращает копию конфигурации клиента.
func (c *LLMClient) Config() Config {
	return c.config
}

// Chat отправляет диалог и возвращает полный ответ (непоточный режим).
func (c *LLMClient) Chat(ctx context.Context, messages []Message, opts ChatOptions) (*Response, error) {
	req := c.buildRequest(messages, opts)

	resp, err := c.client.CreateChatCompletion(ctx, req)
	if err != nil {
		return nil, wrapError("chat", err)
	}

	if len(resp.Choices) == 0 {
		return nil, fmt.Errorf("chat: API вернул пустой список choices")
	}

	return &Response{
		Content:          resp.Choices[0].Message.Content,
		Model:            resp.Model,
		PromptTokens:     resp.Usage.PromptTokens,
		CompletionTokens: resp.Usage.CompletionTokens,
		FinishReason:     string(resp.Choices[0].FinishReason),
	}, nil
}

// Stream отправляет диалог и возвращает канал потоковых фрагментов.
// Канал закрывается после получения [DONE] или при ошибке —
// в последнем чанке будет Done == true (и, возможно, Err).
func (c *LLMClient) Stream(ctx context.Context, messages []Message, opts ChatOptions) (<-chan StreamChunk, error) {
	req := c.buildRequest(messages, opts)

	stream, err := c.client.CreateChatCompletionStream(ctx, req)
	if err != nil {
		return nil, wrapError("stream", err)
	}

	chunks := make(chan StreamChunk)

	go func() {
		defer close(chunks)
		defer stream.Close()

		for {
			part, err := stream.Recv()
			switch {
			case errors.Is(err, io.EOF):
				// Поток успешно завершён.
				chunks <- StreamChunk{Done: true}
				return
			case err != nil:
				// Ошибка чтения потока (сеть, API, отмена).
				chunks <- StreamChunk{Done: true, Err: wrapError("stream", err)}
				return
			}

			if len(part.Choices) > 0 && part.Choices[0].Delta.Content != "" {
				// Отправляем фрагмент; учитываем отмену контекста,
				// чтобы не зависнуть, если потребитель перестал читать.
				select {
				case chunks <- StreamChunk{Content: part.Choices[0].Delta.Content}:
				case <-ctx.Done():
					chunks <- StreamChunk{Done: true, Err: wrapError("stream", ctx.Err())}
					return
				}
			}
		}
	}()

	return chunks, nil
}

// buildRequest — общий конструктор запроса для Chat и Stream.
func (c *LLMClient) buildRequest(messages []Message, opts ChatOptions) openai.ChatCompletionRequest {
	msgs := make([]openai.ChatCompletionMessage, 0, len(messages)+1)

	// Системная инструкция добавляется первой, если задана.
	if opts.SystemPrompt != "" {
		msgs = append(msgs, openai.ChatCompletionMessage{
			Role:    openai.ChatMessageRoleSystem,
			Content: opts.SystemPrompt,
		})
	}

	for _, m := range messages {
		msgs = append(msgs, openai.ChatCompletionMessage{
			Role:    toOpenAIRole(m.Role),
			Content: m.Content,
		})
	}

	// Модель из опций имеет приоритет над конфигурацией.
	model := opts.Model
	if model == "" {
		model = c.config.Model
	}

	req := openai.ChatCompletionRequest{
		Model:    model,
		Messages: msgs,
	}

	if opts.Temperature != nil {
		req.Temperature = *opts.Temperature
	}
	if opts.MaxTokens > 0 {
		req.MaxTokens = opts.MaxTokens
	}

	return req
}

// toOpenAIRole преобразует строковую роль в константу go-openai.
// В go-openai роли — нетипизированные строковые константы,
// поэтому возвращаемый тип — string.
func toOpenAIRole(role string) string {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "system":
		return openai.ChatMessageRoleSystem
	case "assistant":
		return openai.ChatMessageRoleAssistant
	default:
		return openai.ChatMessageRoleUser
	}
}

// wrapError классифицирует ошибку и оборачивает её с контекстом операции.
func wrapError(op string, err error) error {
	if err == nil {
		return nil
	}

	// Таймаут: от контекста или от сетевого слоя.
	if errors.Is(err, context.DeadlineExceeded) || isTimeout(err) {
		return fmt.Errorf("%s: %w (%v)", op, ErrTimeout, err)
	}

	// Явная отмена контекста.
	if errors.Is(err, context.Canceled) {
		return fmt.Errorf("%s: запрос отменён (%v)", op, err)
	}

	// Ошибка самого API (неверный ключ, лимиты и т.п.).
	var apiErr *openai.APIError
	if errors.As(err, &apiErr) {
		return fmt.Errorf("%s: ошибка API [%s]: %s", op, apiErr.Code, apiErr.Message)
	}

	// Сетевые ошибки (соединение отклонено, DNS и т.п.).
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return fmt.Errorf("%s: %w (%v)", op, ErrNetwork, err)
	}

	return fmt.Errorf("%s: %w", op, err)
}

// isTimeout проверяет, является ли ошибка сетевой таймаут-ошибкой.
func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}
