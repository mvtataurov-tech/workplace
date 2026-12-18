//go:build integration

package integration

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

var hi = []llm.Message{
	{Role: "system", Content: "Ты помощник."},
	{Role: "user", Content: "Привет"},
}

func TestLLMChatRoundTrip(t *testing.T) {
	srv := newLLMServer(t, always(reply{Content: "Здравствуйте"}))
	client := newClient(t, srv, nil)

	resp, err := client.Chat(context.Background(), hi, llm.ChatOptions{})
	require.NoError(t, err)
	assert.Equal(t, "Здравствуйте", resp.Content)
	assert.False(t, resp.Cached)

	req := srv.Requests()[0]
	assert.Equal(t, "primary-model", req.Model)
	require.Len(t, req.Messages, 2)
	assert.Equal(t, "Привет", req.Messages[1].Content)
}

func TestLLMReasoningIsSeparatedFromContent(t *testing.T) {
	srv := newLLMServer(t, always(reply{Content: "<think>скрытые мысли</think>Ответ"}))
	client := newClient(t, srv, nil)
	resp, err := client.Chat(context.Background(), hi, llm.ChatOptions{})
	require.NoError(t, err)
	assert.Equal(t, "Ответ", resp.Content)
	assert.Contains(t, resp.Reasoning, "скрытые мысли")

	srv2 := newLLMServer(t, always(reply{Content: "Ответ", Reasoning: "рассуждение"}))
	resp, err = newClient(t, srv2, nil).Chat(context.Background(), hi, llm.ChatOptions{})
	require.NoError(t, err)
	assert.Equal(t, "Ответ", resp.Content)
	assert.Equal(t, "рассуждение", resp.Reasoning)
}

func TestLLMStreamAssemblesChunks(t *testing.T) {
	text := "Потоковый ответ, достаточно длинный для нескольких SSE-кусков."
	srv := newLLMServer(t, always(reply{Content: text}))
	client := newClient(t, srv, nil)

	ch, err := client.Stream(context.Background(), hi, llm.ChatOptions{})
	require.NoError(t, err)
	var b strings.Builder
	chunks, done := 0, false
	for c := range ch {
		require.NoError(t, c.Err)
		b.WriteString(c.Content)
		if c.Content != "" {
			chunks++
		}
		done = done || c.Done
	}
	assert.Equal(t, text, b.String())
	assert.Greater(t, chunks, 1, "ответ пришёл несколькими кусками")
	assert.True(t, done)
	assert.True(t, srv.Requests()[0].Stream)
}

func TestLLMRetriesTransientErrors(t *testing.T) {
	cases := map[string]struct {
		status int
		kind   llm.EventKind
	}{
		"500": {500, llm.EventRetry},
		"503": {503, llm.EventRetry},
		"429": {429, llm.EventRateLimit},
	}
	for name, tc := range cases {
		status, kind := tc.status, tc.kind
		t.Run(name, func(t *testing.T) {
			srv := newLLMServer(t, func(n int, _ chatRequest) reply {
				if n < 2 {
					return reply{Status: status}
				}
				return reply{Content: "наконец"}
			})
			client := newClient(t, srv, nil)
			var mu sync.Mutex
			var events []llm.Event
			client.SetEventHandler(func(e llm.Event) {
				mu.Lock()
				events = append(events, e)
				mu.Unlock()
			})

			resp, err := client.Chat(context.Background(), hi, llm.ChatOptions{})
			require.NoError(t, err)
			assert.Equal(t, "наконец", resp.Content)
			assert.Equal(t, 3, srv.Calls())

			mu.Lock()
			defer mu.Unlock()
			retries := 0
			for _, e := range events {
				if e.Kind == kind {
					retries++
				}
			}
			assert.Equal(t, 2, retries, "UI получил события повторов")
		})
	}
}

func TestLLMDoesNotRetryClientErrors(t *testing.T) {
	srv := newLLMServer(t, always(reply{Status: 401}))
	client := newClient(t, srv, nil)
	_, err := client.Chat(context.Background(), hi, llm.ChatOptions{})
	require.Error(t, err)
	assert.Equal(t, 1, srv.Calls(), "401 повторять бессмысленно")
}

func TestLLMFallbackModel(t *testing.T) {
	srv := newLLMServer(t, func(_ int, req chatRequest) reply {
		if req.Model == "primary-model" {
			return reply{Status: 503}
		}
		return reply{Content: "ответ запасной модели"}
	})
	client := newClient(t, srv, func(c *llm.Config) {
		c.FallbackModel = "backup-model"
		c.Retry = fastRetry(2)
	})

	resp, err := client.Chat(context.Background(), hi, llm.ChatOptions{})
	require.NoError(t, err)
	assert.Equal(t, "ответ запасной модели", resp.Content)

	var models []string
	for _, r := range srv.Requests() {
		models = append(models, r.Model)
	}
	assert.Equal(t, []string{"primary-model", "primary-model", "backup-model"}, models)
}

func TestLLMTimeout(t *testing.T) {
	srv := newLLMServer(t, always(reply{Content: "поздно", Delay: 2 * time.Second}))
	client := newClient(t, srv, func(c *llm.Config) {
		c.Timeout = 100 * time.Millisecond
		c.Retry = fastRetry(1)
	})
	_, err := client.Chat(context.Background(), hi, llm.ChatOptions{})
	require.Error(t, err)
	assert.True(t, errors.Is(err, llm.ErrTimeout), "ожидался ErrTimeout, получено: %v", err)
}

func TestLLMContextCancel(t *testing.T) {
	srv := newLLMServer(t, always(reply{Content: "x", Delay: 5 * time.Second}))
	client := newClient(t, srv, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := client.Chat(ctx, hi, llm.ChatOptions{})
	require.Error(t, err)
	assert.Less(t, time.Since(start), 3*time.Second)
}

func TestLLMCachePersistsAcrossClients(t *testing.T) {
	dir := t.TempDir()
	srv := newLLMServer(t, always(reply{Content: "кэшируемый"}))

	first := newClient(t, srv, nil, llm.NewCache(dir))
	r1, err := first.Chat(context.Background(), hi, llm.ChatOptions{})
	require.NoError(t, err)
	assert.False(t, r1.Cached)

	// «Перезапуск приложения»: новый клиент и новый Cache на том же каталоге.
	second := newClient(t, srv, nil, llm.NewCache(dir))
	r2, err := second.Chat(context.Background(), hi, llm.ChatOptions{})
	require.NoError(t, err)
	assert.True(t, r2.Cached)
	assert.Equal(t, "кэшируемый", r2.Content)
	assert.Equal(t, 1, srv.Calls())

	r3, err := second.Chat(context.Background(), hi, llm.ChatOptions{NoCache: true})
	require.NoError(t, err)
	assert.False(t, r3.Cached)
	assert.Equal(t, 2, srv.Calls())
}

func TestLLMErrorsAreNotCached(t *testing.T) {
	srv := newLLMServer(t, func(n int, _ chatRequest) reply {
		if n == 0 {
			return reply{Status: 500}
		}
		return reply{Content: "ok"}
	})
	cache := llm.NewCache(t.TempDir())
	client := newClient(t, srv, func(c *llm.Config) { c.Retry = fastRetry(1) }, cache)

	_, err := client.Chat(context.Background(), hi, llm.ChatOptions{})
	require.Error(t, err)
	resp, err := client.Chat(context.Background(), hi, llm.ChatOptions{})
	require.NoError(t, err)
	assert.False(t, resp.Cached)
	assert.Equal(t, 2, srv.Calls())
}
