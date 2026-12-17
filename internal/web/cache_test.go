package web

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// cachedLLM — fakeLLM с кэшем и событием клиента.
type cachedLLM struct {
	fakeLLM
	cache *llm.Cache
	event *llm.Event
}

func (c *cachedLLM) Cache() *llm.Cache { return c.cache }

func (c *cachedLLM) Stream(ctx context.Context, msgs []llm.Message, opts llm.ChatOptions) (<-chan llm.StreamChunk, error) {
	if c.event != nil && opts.OnEvent != nil {
		opts.OnEvent(*c.event)
	}
	return c.fakeLLM.Stream(ctx, msgs, opts)
}

func newCachedEnv(t *testing.T, p *cachedLLM) *env {
	t.Helper()
	for _, k := range []string{llm.EnvEndpoint, llm.EnvAPIKey, llm.EnvModel, llm.EnvMaxTokens, llm.EnvStreamUsage} {
		t.Setenv(k, "")
	}
	s, err := New(Options{
		ConfigPath:  filepath.Join(t.TempDir(), "llm.json"),
		NewProvider: func(llm.Config) llm.LLMProvider { return p },
	})
	require.NoError(t, err)
	ts := httptest.NewServer(s)
	t.Cleanup(ts.Close)
	return &env{srv: s, ts: ts, llm: &p.fakeLLM}
}

func TestCacheStatsAndClearEndpoints(t *testing.T) {
	cache := llm.NewCache(t.TempDir())
	msgs := []llm.Message{{Role: "user", Content: "q"}}
	cache.Set(msgs, "a", 12)
	_, hit := cache.Get(msgs)
	require.True(t, hit)
	e := newCachedEnv(t, &cachedLLM{cache: cache})

	resp, body := e.do(t, "GET", "/api/cache/stats", "")
	require.Equal(t, 200, resp.StatusCode)
	var st struct {
		Available bool          `json:"available"`
		Stats     cacheStatsDTO `json:"stats"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &st))
	assert.True(t, st.Available)
	assert.Equal(t, 1, st.Stats.Hits)
	assert.Equal(t, 12, st.Stats.TokensSaved)
	assert.Equal(t, 1, st.Stats.Entries)
	assert.InDelta(t, 1.0, st.Stats.HitRatio, 0.001)

	resp, body = e.do(t, "POST", "/api/cache/clear", `{}`)
	require.Equal(t, 200, resp.StatusCode)
	assert.Contains(t, body, `"removed":1`)
	assert.Equal(t, 0, cache.Stats().Entries)
}

func TestCacheEndpointsWithoutCache(t *testing.T) {
	e := newEnv(t, &fakeLLM{})
	_, body := e.do(t, "GET", "/api/cache/stats", "")
	assert.Contains(t, body, `"available":false`)
	resp, _ := e.do(t, "POST", "/api/cache/clear", `{}`)
	assert.Equal(t, 404, resp.StatusCode)
}

func TestChatCacheCommands(t *testing.T) {
	cache := llm.NewCache(t.TempDir())
	cache.Set([]llm.Message{{Role: "user", Content: "q"}}, "a", 7)
	f := &cachedLLM{cache: cache}
	e := newCachedEnv(t, f)

	resp, body := e.do(t, "POST", "/api/chat", `{"message":"/cache-stats"}`)
	require.Equal(t, 200, resp.StatusCode)
	evs := readSSE(t, strings.NewReader(body))
	assert.Equal(t, []string{"start", "token", "done"}, names(evs))
	assert.Contains(t, evs[1].Data["t"], "записей 1")

	_, body = e.do(t, "POST", "/api/chat", `{"message":"/clear-cache"}`)
	evs = readSSE(t, strings.NewReader(body))
	assert.Contains(t, evs[1].Data["t"], "удалено записей: 1")
	assert.Equal(t, 0, cache.Stats().Entries)

	// Команды не попадают в историю и не доходят до модели.
	_, state := e.do(t, "GET", "/api/state", "")
	assert.Contains(t, state, `"history":[]`)
	assert.Nil(t, f.gotHist)
}

func TestChatEmitsStatusEvents(t *testing.T) {
	f := &cachedLLM{
		cache: llm.NewCache(t.TempDir()),
		event: &llm.Event{Kind: llm.EventRateLimit, Delay: 5e9, Attempt: 1, MaxAttempts: 3},
	}
	f.chunks = []llm.StreamChunk{{Content: "ok", Cached: true}, {Done: true}}
	e := newCachedEnv(t, f)

	_, body := e.do(t, "POST", "/api/chat", `{"message":"hi"}`)
	evs := readSSE(t, strings.NewReader(body))
	assert.Equal(t, []string{"start", "status", "status", "token", "done"}, names(evs))
	assert.Contains(t, evs[1].Data["message"], "Превышен лимит, ждем 5 сек.")
	assert.Equal(t, "ответ из кэша", evs[2].Data["message"])
	assert.False(t, f.gotOpts.NoCache)

	e.do(t, "POST", "/api/chat", `{"retry":true}`)
	assert.True(t, f.gotOpts.NoCache, "повтор идёт мимо кэша")
}

func TestCacheHitEventNotDuplicatedAsStatus(t *testing.T) {
	f := &cachedLLM{
		cache: llm.NewCache(t.TempDir()),
		event: &llm.Event{Kind: llm.EventCacheHit},
	}
	f.chunks = []llm.StreamChunk{{Content: "ok", Cached: true}, {Done: true}}
	e := newCachedEnv(t, f)

	_, body := e.do(t, "POST", "/api/chat", `{"message":"hi"}`)
	evs := readSSE(t, strings.NewReader(body))
	assert.Equal(t, []string{"start", "status", "token", "done"}, names(evs), "одно сообщение «ответ из кэша»")
}
