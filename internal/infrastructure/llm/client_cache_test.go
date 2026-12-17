package llm

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func cachedClient(t *testing.T, cfg Config, handlers ...http.HandlerFunc) (*LLMClient, *scripted, *Cache) {
	t.Helper()
	client, sc, _, _ := retryClient(t, cfg, handlers...)
	cache := NewCache(t.TempDir())
	client.SetCache(cache)
	return client, sc, cache
}

func TestChatServedFromCache(t *testing.T) {
	client, sc, cache := cachedClient(t, Config{}, okHandler)

	first, err := client.Chat(context.Background(), hello, ChatOptions{})
	require.NoError(t, err)
	assert.False(t, first.Cached)

	second, err := client.Chat(context.Background(), hello, ChatOptions{})
	require.NoError(t, err)
	assert.True(t, second.Cached)
	assert.Equal(t, first.Content, second.Content)
	assert.Equal(t, 1, sc.calls, "второй запрос не дошёл до сервера")

	s := cache.Stats()
	assert.Equal(t, 1, s.Hits)
	assert.Equal(t, 1, s.Misses)
	assert.Positive(t, s.TokensSaved)
}

func TestChatNoCacheOption(t *testing.T) {
	client, sc, _ := cachedClient(t, Config{}, okHandler)
	_, err := client.Chat(context.Background(), hello, ChatOptions{})
	require.NoError(t, err)
	resp, err := client.Chat(context.Background(), hello, ChatOptions{NoCache: true})
	require.NoError(t, err)
	assert.False(t, resp.Cached)
	assert.Equal(t, 2, sc.calls)
}

func TestChatDifferentModelDifferentKey(t *testing.T) {
	client, sc, _ := cachedClient(t, Config{Model: "a"}, okHandler)
	_, err := client.Chat(context.Background(), hello, ChatOptions{})
	require.NoError(t, err)
	client.config.Model = "b"
	_, err = client.Chat(context.Background(), hello, ChatOptions{})
	require.NoError(t, err)
	assert.Equal(t, 2, sc.calls)
}

func TestChatCacheDisabled(t *testing.T) {
	client, sc, cache := cachedClient(t, Config{}, okHandler)
	cache.SetEnabled(false)
	for i := 0; i < 2; i++ {
		_, err := client.Chat(context.Background(), hello, ChatOptions{})
		require.NoError(t, err)
	}
	assert.Equal(t, 2, sc.calls)
}

func TestChatErrorsAreNotCached(t *testing.T) {
	client, sc, cache := cachedClient(t, Config{Retry: &RetryConfig{MaxAttempts: 1}}, errHandler(500, `{}`), okHandler)
	_, err := client.Chat(context.Background(), hello, ChatOptions{})
	require.Error(t, err)
	resp, err := client.Chat(context.Background(), hello, ChatOptions{})
	require.NoError(t, err)
	assert.False(t, resp.Cached)
	assert.Equal(t, 2, sc.calls)
	assert.Equal(t, 1, cache.Stats().Entries)
}

func TestChatTruncatedByLengthNotCached(t *testing.T) {
	body := `{"choices":[{"message":{"role":"assistant","content":"обрыв"},"finish_reason":"length"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`
	h := func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }
	client, sc, _ := cachedClient(t, Config{}, h)
	for i := 0; i < 2; i++ {
		_, err := client.Chat(context.Background(), hello, ChatOptions{})
		require.NoError(t, err)
	}
	assert.Equal(t, 2, sc.calls)
}

func TestChatInvalidatedByTag(t *testing.T) {
	client, sc, cache := cachedClient(t, Config{}, okHandler)
	opts := ChatOptions{CacheTags: []string{"story"}}
	_, err := client.Chat(context.Background(), hello, opts)
	require.NoError(t, err)

	removed, changed, err := cache.SyncDependencies([]string{"requirements", "story"}, map[string]string{"requirements": "v1", "story": "v1"})
	require.NoError(t, err)
	assert.Zero(t, removed)
	assert.Empty(t, changed)

	removed, changed, err = cache.SyncDependencies([]string{"requirements", "story"}, map[string]string{"requirements": "v2", "story": "v1"})
	require.NoError(t, err)
	assert.Equal(t, 1, removed, "изменились требования — кэш Story недействителен")
	assert.Equal(t, []string{"requirements"}, changed)

	_, err = client.Chat(context.Background(), hello, opts)
	require.NoError(t, err)
	assert.Equal(t, 2, sc.calls)
}

func TestChatTTLExpiry(t *testing.T) {
	client, sc, cache := cachedClient(t, Config{}, okHandler)
	now := time.Now()
	cache.SetClock(func() time.Time { return now })
	client.now = func() time.Time { return now }

	_, err := client.Chat(context.Background(), hello, ChatOptions{})
	require.NoError(t, err)
	now = now.Add(25 * time.Hour)
	_, err = client.Chat(context.Background(), hello, ChatOptions{})
	require.NoError(t, err)
	assert.Equal(t, 2, sc.calls)
}

func TestStreamMissThenHit(t *testing.T) {
	sse := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"при\"}}]}\n\n"+
			"data: {\"choices\":[{\"delta\":{\"content\":\"вет\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}
	client, sc, cache := cachedClient(t, Config{}, sse)

	read := func() (string, bool) {
		ch, err := client.Stream(context.Background(), hello, ChatOptions{})
		require.NoError(t, err)
		var text string
		cached := false
		for c := range ch {
			require.NoError(t, c.Err)
			text += c.Content
			cached = cached || c.Cached
		}
		return text, cached
	}
	text, cached := read()
	assert.Equal(t, "привет", text)
	assert.False(t, cached)

	text, cached = read()
	assert.Equal(t, "привет", text)
	assert.True(t, cached)
	assert.Equal(t, 1, sc.calls)
	assert.Equal(t, 1, cache.Stats().Hits)
}

func TestCacheOf(t *testing.T) {
	client := NewLLMClient(Config{Endpoint: "http://x/v1", Model: "m"}, NewCache(t.TempDir()))
	assert.NotNil(t, CacheOf(client))
	assert.Nil(t, CacheOf(nil))
	assert.Nil(t, CacheOf(NewLLMClient(Config{Endpoint: "http://x/v1", Model: "m"})))
}

func TestFallbackAnswerNotCachedUnderPrimaryKey(t *testing.T) {
	cfg := Config{Model: "gpt-4", FallbackModel: "gpt-3.5-turbo"}
	client, sc, cache := cachedClient(t, cfg,
		errHandler(404, `{"error":{"message":"model gpt-4 not found","code":"model_not_found"}}`),
		okHandler, okHandler)

	_, err := client.Chat(context.Background(), hello, ChatOptions{})
	require.NoError(t, err)
	assert.Equal(t, 0, cache.Stats().Entries, "ответ запасной модели не кладётся в кэш основной")

	resp, err := client.Chat(context.Background(), hello, ChatOptions{})
	require.NoError(t, err)
	assert.False(t, resp.Cached)
	assert.Equal(t, []string{"gpt-4", "gpt-3.5-turbo", "gpt-4"}, sc.models)
}

func TestStreamFinishLengthNotCached(t *testing.T) {
	sse := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"обрыв\"},\"finish_reason\":\"length\"}]}\n\ndata: [DONE]\n\n")
	}
	client, sc, cache := cachedClient(t, Config{}, sse, sse)
	for i := 0; i < 2; i++ {
		ch, err := client.Stream(context.Background(), hello, ChatOptions{})
		require.NoError(t, err)
		for c := range ch {
			require.NoError(t, c.Err)
		}
	}
	assert.Equal(t, 2, sc.calls)
	assert.Equal(t, 0, cache.Stats().Entries)
}

func TestCacheKeyDependsOnEndpoint(t *testing.T) {
	client, _, _ := cachedClient(t, Config{Endpoint: "http://a.example/v1"}, okHandler)
	a := client.cacheKey(hello, ChatOptions{})
	client.config.Endpoint = "http://b.example/v1"
	b := client.cacheKey(hello, ChatOptions{})
	assert.NotEqual(t, a.Hash(), b.Hash())
}

func TestNotFoundWithoutModelDoesNotFallBack(t *testing.T) {
	cfg := Config{Model: "gpt-4", FallbackModel: "gpt-3.5-turbo"}
	client, sc, _ := cachedClient(t, cfg, errHandler(404, `{"error":{"message":"Not Found"}}`), okHandler)
	_, err := client.Chat(context.Background(), hello, ChatOptions{})
	require.Error(t, err)
	assert.Equal(t, []string{"gpt-4"}, sc.models)
}

func TestRedactWiderPatterns(t *testing.T) {
	for _, in := range []string{
		"key sk-abcdef123456", "Authorization: Bearer abcdefgh.ijkl", "ghp_abcdefghij1234567890",
		`{"api_key":"supersecret1"}`, "apikey=abcd1234", "xoxb-1234567890-abc",
	} {
		out := Redact(in)
		assert.NotContains(t, out, "abcdef123456", in)
		assert.NotContains(t, out, "supersecret1", in)
		assert.NotContains(t, out, "abcd1234", in)
		assert.NotContains(t, out, "1234567890", in)
		assert.NotContains(t, out, "ijkl", in)
	}
	assert.Equal(t, "обычный текст", Redact("обычный текст"))
}

func TestTruncateRunes(t *testing.T) {
	assert.Equal(t, "ab…", truncateRunes("abcdef", 2))
	assert.Equal(t, "abc", truncateRunes("abc", 5))
}

func TestApplyProjectConfigKeepsModelOnBadRetry(t *testing.T) {
	t.Setenv(EnvModel, "")
	cfg, err := ApplyProjectConfig(Config{Model: "a"}, writeYAML(t, "llm:\n  model: b\n  fallback_model: c\n  retry:\n    max_attempts: -3\n"))
	require.Error(t, err)
	assert.Equal(t, "b", cfg.Model)
	assert.Equal(t, "c", cfg.FallbackModel)
	assert.Nil(t, cfg.Retry)
}
