package ui

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// cachedMock — провайдер с кэшем, запоминающий параметры запроса и
// сообщающий о событиях клиента.
type cachedMock struct {
	mockLLMClient
	cache *llm.Cache
	opts  llm.ChatOptions
}

func (m *cachedMock) Cache() *llm.Cache { return m.cache }

func (m *cachedMock) Stream(ctx context.Context, msgs []llm.Message, opts llm.ChatOptions) (<-chan llm.StreamChunk, error) {
	m.opts = opts
	if opts.OnEvent != nil {
		opts.OnEvent(llm.Event{Kind: llm.EventRateLimit, Delay: 5e9, Attempt: 1, MaxAttempts: 3})
	}
	return m.mockLLMClient.Stream(ctx, msgs, opts)
}

func TestCacheCommands(t *testing.T) {
	cache := llm.NewCache(t.TempDir())
	cache.Set([]llm.Message{{Role: "user", Content: "q"}}, "a", 10)
	_, hit := cache.Get([]llm.Message{{Role: "user", Content: "q"}})
	require.True(t, hit)

	app := NewAppWithClient(&cachedMock{cache: cache})
	sendChat(t, app, "/cache-stats")
	msg := lastSystemMessage(app)
	assert.Contains(t, msg, "попаданий 1")
	assert.Contains(t, msg, "10")

	sendChat(t, app, "/clear-cache")
	assert.Contains(t, lastSystemMessage(app), "удалено записей: 1")
	assert.Equal(t, 0, cache.Stats().Entries)
}

func TestCacheCommandsWithoutCache(t *testing.T) {
	app := NewAppWithClient(&mockLLMClient{})
	sendChat(t, app, "/cache-stats")
	assert.Contains(t, lastSystemMessage(app), "не подключён")
	sendChat(t, app, "/clear-cache")
	assert.Contains(t, lastSystemMessage(app), "не подключён")
}

func TestHelpMentionsCacheCommands(t *testing.T) {
	var cmds []string
	for _, c := range chatCommandHelp {
		cmds = append(cmds, c[0])
	}
	assert.Contains(t, cmds, "/cache-stats")
	assert.Contains(t, cmds, "/clear-cache")
}

func TestChatPassesCacheTagsAndShowsNotice(t *testing.T) {
	mock := &cachedMock{mockLLMClient: mockLLMClient{chunks: []llm.StreamChunk{{Content: "ok", Cached: true}, {Done: true}}}}
	chat := NewChatPanel(mock)
	chat.SetCacheTags(func() []string { return []string{"stories"} })
	synced := 0
	chat.SetBeforeSend(func() { synced++ })

	cmd := chat.SendMessage("привет")
	require.NotNil(t, cmd)
	msg := cmd()
	assert.Equal(t, 1, synced)
	assert.Equal(t, []string{"stories"}, mock.opts.CacheTags)
	assert.False(t, mock.opts.NoCache)
	assert.Contains(t, chat.Notice(), "Превышен лимит, ждем 5 сек.")

	updated, _ := chat.Update(msg)
	assert.Equal(t, "ответ из кэша", updated.Notice())
	assert.Contains(t, updated.statusLines(80)[len(updated.statusLines(80))-1], "ответ из кэша")
}

func TestRetryBypassesCache(t *testing.T) {
	mock := &cachedMock{mockLLMClient: mockLLMClient{err: errors.New("сеть")}}
	chat := NewChatPanel(mock)

	msg := chat.SendMessage("вопрос")()
	chat.Update(msg)
	require.True(t, chat.CanRetry())

	cmd := chat.Retry()
	require.NotNil(t, cmd)
	cmd()
	assert.True(t, mock.opts.NoCache, "повтор идёт мимо кэша")

	chat.CancelStreaming()
	chat.canRetry = false
	chat.SendMessage("другой")()
	assert.False(t, mock.opts.NoCache)
}
