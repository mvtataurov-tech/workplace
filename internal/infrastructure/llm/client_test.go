package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// =====================================================================
// Интеграционные тесты — требуют реальный API (OPENAI_API_KEY).
// Пропускаются, если ключ не задан.
// =====================================================================

func TestLLMClientChat(t *testing.T) {
	config := Config{
		Endpoint: "https://api.openai.com/v1",
		APIKey:   os.Getenv("OPENAI_API_KEY"),
		Model:    "gpt-3.5-turbo",
	}
	if config.APIKey == "" {
		t.Skip("OPENAI_API_KEY не задан — пропускаем интеграционный тест")
	}

	client := NewLLMClient(config)

	response, err := client.Chat(context.Background(), []Message{
		{Role: "user", Content: "Say hello"},
	}, ChatOptions{})

	require.NoError(t, err)
	assert.NotEmpty(t, response.Content)
}

func TestLLMClientStream(t *testing.T) {
	config := Config{
		Endpoint: "https://api.openai.com/v1",
		APIKey:   os.Getenv("OPENAI_API_KEY"),
		Model:    "gpt-3.5-turbo",
	}
	if config.APIKey == "" {
		t.Skip("OPENAI_API_KEY не задан — пропускаем интеграционный тест")
	}

	client := NewLLMClient(config)

	chunks, err := client.Stream(context.Background(), []Message{
		{Role: "user", Content: "Say hello in one word"},
	}, ChatOptions{})
	require.NoError(t, err)

	var sb strings.Builder
	for chunk := range chunks {
		require.NoError(t, chunk.Err)
		sb.WriteString(chunk.Content)
		if chunk.Done {
			break
		}
	}

	assert.NotEmpty(t, sb.String())
	t.Logf("Стриминговый ответ: %q", sb.String())
}

// =====================================================================
// Юнит-тесты — httptest-сервер, имитирующий OpenAI-совместимый API.
// =====================================================================

// mockHandler обрабатывает запросы мока: отдаёт JSON для обычного режима
// и SSE-поток для стриминга.
func mockHandler(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Stream bool `json:"stream"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)

	if body.Stream {
		// SSE-поток в формате OpenAI.
		w.Header().Set("Content-Type", "text/event-stream")
		for _, content := range []string{"Привет", ", мир", "!"} {
			fmt.Fprintf(w, "data: %s\n\n", mockChunkJSON(content))
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
		return
	}

	// Обычный JSON-ответ.
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprint(w, `{
		"id": "chatcmpl-1",
		"object": "chat.completion",
		"created": 0,
		"model": "mock-model",
		"choices": [{
			"index": 0,
			"message": {"role": "assistant", "content": "Привет из мока!"},
			"finish_reason": "stop"
		}],
		"usage": {"prompt_tokens": 5, "completion_tokens": 4, "total_tokens": 9}
	}`)
}

// mockChunkJSON — один чанк SSE-ответа.
//
// ВАЖНО: JSON обязан быть ОДНОСТРОЧНЫМ. В протоколе SSE значением
// события «data:» служит одна строка; многострочный JSON разобрался бы
// только через несколько строк «data:», а go-openai парсит каждую строку
// после префикса отдельно — и упал с «unexpected end of JSON input».
func mockChunkJSON(content string) string {
	return fmt.Sprintf(`{"id":"chatcmpl-1","object":"chat.completion.chunk","created":0,"model":"mock-model","choices":[{"index":0,"delta":{"content":%q},"finish_reason":null}]}`, content)
}

// newMockClient создаёт клиент, указывающий на httptest-сервер.
func newMockClient(t *testing.T) (*LLMClient, func()) {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(mockHandler))

	client := NewLLMClient(Config{
		Endpoint: srv.URL + "/v1",
		APIKey:   "test-key",
		Model:    "mock-model",
	})

	return client, srv.Close
}

func TestChatWithMockServer(t *testing.T) {
	client, closeSrv := newMockClient(t)
	defer closeSrv()

	response, err := client.Chat(context.Background(), []Message{
		{Role: "user", Content: "Привет"},
	}, ChatOptions{})

	require.NoError(t, err)
	assert.Equal(t, "Привет из мока!", response.Content)
	assert.Equal(t, "mock-model", response.Model)
	assert.Equal(t, "stop", response.FinishReason)
	assert.Equal(t, 5, response.PromptTokens)
}

func TestStreamWithMockServer(t *testing.T) {
	client, closeSrv := newMockClient(t)
	defer closeSrv()

	chunks, err := client.Stream(context.Background(), []Message{
		{Role: "user", Content: "Привет"},
	}, ChatOptions{})
	require.NoError(t, err)

	var sb strings.Builder
	for chunk := range chunks {
		require.NoError(t, chunk.Err)
		sb.WriteString(chunk.Content)
		if chunk.Done {
			break
		}
	}

	assert.Equal(t, "Привет, мир!", sb.String())
}

// =====================================================================
// Тесты обработки ошибок.
// =====================================================================

// TestChatTimeout — таймаут через контекст должен давать ErrTimeout.
func TestChatTimeout(t *testing.T) {
	// Сервер, который «думает» 500 мс.
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(500 * time.Millisecond)
		w.Write([]byte(`{}`))
	}))
	defer slow.Close()

	client := NewLLMClient(Config{
		Endpoint: slow.URL + "/v1",
		APIKey:   "test-key",
		Model:    "mock-model",
	})

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	_, err := client.Chat(ctx, []Message{{Role: "user", Content: "hi"}}, ChatOptions{})

	require.Error(t, err)
	assert.ErrorIs(t, err, ErrTimeout)
}

// TestChatInvalidAPIKey — ошибка API (401) должна классифицироваться
// и содержать код ошибки.
func TestChatInvalidAPIKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{
			"error": {
				"message": "Incorrect API key provided",
				"type": "invalid_request_error",
				"param": null,
				"code": "invalid_api_key"
			}
		}`)
	}))
	defer srv.Close()

	client := NewLLMClient(Config{
		Endpoint: srv.URL + "/v1",
		APIKey:   "bad-key",
		Model:    "mock-model",
	})

	_, err := client.Chat(context.Background(), []Message{{Role: "user", Content: "hi"}}, ChatOptions{})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid_api_key")
}
