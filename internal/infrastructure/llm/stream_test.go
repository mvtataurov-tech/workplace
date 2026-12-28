package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sseChunk пишет один SSE-фрагмент и сбрасывает буфер.
func sseChunk(w http.ResponseWriter, data string) {
	fmt.Fprintf(w, "data: %s\n\n", data)
	w.(http.Flusher).Flush()
}

func contentChunk(s string) string {
	return fmt.Sprintf(`{"id":"1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":%q}}]}`, s)
}

func newStreamClient(t *testing.T, h http.HandlerFunc, cfg Config) *LLMClient {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	cfg.Endpoint = srv.URL + "/v1"
	cfg.APIKey = "k"
	cfg.Model = "m"
	return NewLLMClient(cfg)
}

func TestStreamUsageChunkAndRequestOption(t *testing.T) {
	bodies := make(chan map[string]any, 2)
	client := newStreamClient(t, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		bodies <- body

		w.Header().Set("Content-Type", "text/event-stream")
		sseChunk(w, contentChunk("при"))
		sseChunk(w, contentChunk("вет"))
		sseChunk(w, `{"id":"1","object":"chat.completion.chunk","choices":[],"usage":{"prompt_tokens":7,"completion_tokens":2,"total_tokens":9}}`)
		sseChunk(w, "[DONE]")
	}, Config{})

	msgs := []Message{{Role: "user", Content: "hi"}}

	// С запросом usage.
	ch, err := client.Stream(context.Background(), msgs, ChatOptions{StreamUsage: true})
	require.NoError(t, err)
	var text strings.Builder
	var usage *Usage
	var done bool
	for c := range ch {
		require.NoError(t, c.Err)
		text.WriteString(c.Content)
		if c.Usage != nil {
			usage = c.Usage
		}
		done = done || c.Done
	}
	assert.Equal(t, "привет", text.String())
	require.NotNil(t, usage)
	assert.Equal(t, 2, usage.CompletionTokens)
	assert.Equal(t, 7, usage.PromptTokens)
	assert.True(t, done)
	body := <-bodies
	opts, _ := body["stream_options"].(map[string]any)
	assert.Equal(t, true, opts["include_usage"])

	// Без запроса usage параметр не отправляется.
	ch, err = client.Stream(context.Background(), msgs, ChatOptions{})
	require.NoError(t, err)
	for range ch {
	}
	body = <-bodies
	_, has := body["stream_options"]
	assert.False(t, has, "stream_options только по запросу")
}

func TestStreamCancelClosesConnection(t *testing.T) {
	disconnected := make(chan struct{})
	client := newStreamClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		sseChunk(w, contentChunk("раз"))
		<-r.Context().Done() // ждём, пока клиент закроет соединение
		close(disconnected)
	}, Config{})

	ctx, cancel := context.WithCancel(context.Background())
	ch, err := client.Stream(ctx, []Message{{Role: "user", Content: "hi"}}, ChatOptions{})
	require.NoError(t, err)

	first := <-ch
	require.Equal(t, "раз", first.Content)

	cancel()

	select {
	case <-disconnected:
	case <-time.After(3 * time.Second):
		t.Fatal("сервер не увидел закрытия соединения")
	}

	// Канал закрывается (возможно, после терминального чанка).
	deadline := time.After(3 * time.Second)
	for {
		select {
		case _, ok := <-ch:
			if !ok {
				return
			}
		case <-deadline:
			t.Fatal("канал не закрыт после отмены")
		}
	}
}

// Общий Timeout конфигурации не должен обрывать длинный поток.
func TestStreamLongerThanTimeoutIsNotCut(t *testing.T) {
	client := newStreamClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for i := 0; i < 6; i++ {
			sseChunk(w, contentChunk("x"))
			time.Sleep(100 * time.Millisecond)
		}
		sseChunk(w, "[DONE]")
	}, Config{Timeout: 300 * time.Millisecond})

	ch, err := client.Stream(context.Background(), []Message{{Role: "user", Content: "hi"}}, ChatOptions{})
	require.NoError(t, err)

	n := 0
	for c := range ch {
		require.NoError(t, c.Err)
		n += len(c.Content)
	}
	assert.Equal(t, 6, n, "поток дольше Timeout дочитан целиком")
}

// Сервер не отвечает вовсе — Timeout срабатывает на ожидании заголовков.
func TestStreamHeaderTimeout(t *testing.T) {
	release := make(chan struct{})
	client := newStreamClient(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}, Config{Timeout: 150 * time.Millisecond, Retry: &RetryConfig{MaxAttempts: 1}})
	defer close(release)

	start := time.Now()
	ch, err := client.Stream(context.Background(), []Message{{Role: "user", Content: "hi"}}, ChatOptions{})
	if err == nil {
		c := <-ch
		err = c.Err
	}
	require.Error(t, err)
	assert.Less(t, time.Since(start), 3*time.Second)
}

func TestBuildRequestMaxTokensFallback(t *testing.T) {
	c := NewLLMClient(Config{Endpoint: "http://x/v1", APIKey: "k", Model: "m", MaxTokens: 256})
	msgs := []Message{{Role: "user", Content: "hi"}}

	assert.Equal(t, 256, c.buildRequest(msgs, ChatOptions{}).MaxTokens, "берётся из конфига")
	assert.Equal(t, 64, c.buildRequest(msgs, ChatOptions{MaxTokens: 64}).MaxTokens, "опции важнее конфига")
}

func TestConfigMaxTokens(t *testing.T) {
	path := filepath.Join(t.TempDir(), "llm.json")
	require.NoError(t, os.WriteFile(path, []byte(`{"maxTokens": 512}`), 0o644))

	cfg, err := LoadConfig(path)
	require.NoError(t, err)
	assert.Equal(t, 512, cfg.MaxTokens)

	t.Setenv(EnvMaxTokens, "1000")
	cfg, err = LoadConfig(path)
	require.NoError(t, err)
	assert.Equal(t, 1000, cfg.MaxTokens, "env важнее файла")

	for _, bad := range []string{"abc", "0", "-5"} {
		t.Setenv(EnvMaxTokens, bad)
		_, err = LoadConfig(path)
		assert.Error(t, err, bad)
	}
}

func TestConfigValidate(t *testing.T) {
	hot := float32(3)
	ok := float32(0.7)
	assert.NoError(t, Config{Endpoint: "http://localhost:1234/v1", Temperature: &ok}.Validate())
	assert.NoError(t, Config{}.Validate(), "пустой конфиг — значения по умолчанию")
	assert.Error(t, Config{Endpoint: "localhost:1234"}.Validate())
	assert.Error(t, Config{Endpoint: "ftp://h/v1"}.Validate())
	assert.Error(t, Config{MaxTokens: -1}.Validate())
	assert.Error(t, Config{TimeoutSeconds: 4000}.Validate())
	assert.Error(t, Config{Temperature: &hot}.Validate())
}

func TestSaveAndReadFileConfig(t *testing.T) {
	t.Setenv(EnvMasterPassword, "test-master") // ключ API сохраняется зашифрованным
	path := filepath.Join(t.TempDir(), "nested", "llm.json")

	missing, err := ReadFileConfig(path)
	require.NoError(t, err)
	assert.Equal(t, Config{}, missing)

	temp := float32(0.3)
	in := Config{Endpoint: "http://h/v1", APIKey: "secret", Model: "m", MaxTokens: 10,
		TimeoutSeconds: 20, StreamUsage: true, SystemPrompt: "sys", Temperature: &temp}
	require.NoError(t, SaveConfig(path, in))

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	out, err := ReadFileConfig(path)
	require.NoError(t, err)
	assert.Equal(t, in, out)

	loaded, err := LoadConfig(path)
	require.NoError(t, err)
	assert.Equal(t, 20*time.Second, loaded.Timeout)
	assert.True(t, loaded.StreamUsage)
	assert.Equal(t, "sys", loaded.SystemPrompt)

	assert.Error(t, SaveConfig(path, Config{MaxTokens: -5}), "невалидное не сохраняется")
	assert.Error(t, SaveConfig("", in))
}

func TestLoadConfigOptionalMissingFile(t *testing.T) {
	t.Setenv(EnvModel, "")
	cfg, err := LoadConfigOptional(filepath.Join(t.TempDir(), "none.json"))
	require.NoError(t, err)
	assert.Equal(t, DefaultModel, cfg.Model)
}

func TestEnvOverridesAndStreamUsageEnv(t *testing.T) {
	for _, k := range []string{EnvEndpoint, EnvAPIKey, EnvModel, EnvMaxTokens, EnvStreamUsage} {
		t.Setenv(k, "")
	}
	assert.Empty(t, EnvOverrides())

	t.Setenv(EnvModel, "x")
	t.Setenv(EnvStreamUsage, "true")
	assert.Equal(t, []string{"model", "streamUsage"}, EnvOverrides())

	cfg, err := LoadConfig("")
	require.NoError(t, err)
	assert.True(t, cfg.StreamUsage)
}

func TestBuildRequestSystemPromptAndTemperatureFallback(t *testing.T) {
	temp := float32(0.2)
	c := NewLLMClient(Config{Endpoint: "http://x/v1", APIKey: "k", Model: "m", SystemPrompt: "cfg-sys", Temperature: &temp})
	msgs := []Message{{Role: "user", Content: "hi"}}

	req := c.buildRequest(msgs, ChatOptions{})
	require.Len(t, req.Messages, 2)
	assert.Equal(t, "cfg-sys", req.Messages[0].Content)
	assert.InDelta(t, 0.2, req.Temperature, 0.001)

	over := float32(1.5)
	req = c.buildRequest(msgs, ChatOptions{SystemPrompt: "opt-sys", Temperature: &over})
	assert.Equal(t, "opt-sys", req.Messages[0].Content)
	assert.InDelta(t, 1.5, req.Temperature, 0.001)
}
