package ui

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// =====================================================================
// Мок LLM-клиента.
// =====================================================================

// mockLLMClient — мок llm.LLMProvider для тестов чат-панели.
type mockLLMClient struct {
	chunks []llm.StreamChunk // фрагменты, которые вернёт Stream
	err    error             // ошибка запуска стрима (например, сеть)
}

func (m *mockLLMClient) Chat(ctx context.Context, messages []llm.Message, opts llm.ChatOptions) (*llm.Response, error) {
	return &llm.Response{Content: "ок", Model: "mock-model"}, nil
}

func (m *mockLLMClient) ChatWithTools(ctx context.Context, messages []llm.Message, _ []llm.Tool, opts llm.ChatOptions) (*llm.Response, error) {
	return m.Chat(ctx, messages, opts)
}

func (m *mockLLMClient) Stream(ctx context.Context, messages []llm.Message, opts llm.ChatOptions) (<-chan llm.StreamChunk, error) {
	if m.err != nil {
		return nil, m.err
	}

	ch := make(chan llm.StreamChunk, len(m.chunks)+1)
	go func() {
		defer close(ch)
		for _, chunk := range m.chunks {
			ch <- chunk
		}
	}()
	return ch, nil
}

// =====================================================================
// Тесты чат-панели.
// =====================================================================

// TestChatMessageSending — сообщение пользователя добавляется в историю.
func TestChatMessageSending(t *testing.T) {
	chat := NewChatPanel(&mockLLMClient{})

	cmd := chat.SendMessage("Hello")

	assert.Equal(t, 1, len(chat.messages))
	assert.Equal(t, "user", chat.messages[0].Role)
	assert.Equal(t, "Hello", chat.messages[0].Content)
	assert.True(t, chat.loading) // запрос к LLM запущен
	assert.NotNil(t, cmd)        // команда стрима возвращена
	assert.Empty(t, chat.input)  // поле ввода очищено
}

// TestChatLLMResponse — ответ LLM добавляется в историю сообщений.
func TestChatLLMResponse(t *testing.T) {
	mock := &mockLLMClient{chunks: []llm.StreamChunk{
		{Content: "Привет"},
		{Content: ", мир!"},
		{Done: true},
	}}

	chat := NewChatPanel(mock)

	cmd := chat.SendMessage("Hello")
	require.NotNil(t, cmd)

	// Прокручиваем поток до конца: каждая команда доставляет один чанк.
	msg := cmd()
	for {
		chunkMsg, ok := msg.(llmChunkMsg)
		require.True(t, ok, "команда должна возвращать llmChunkMsg")

		chat, cmd = chat.Update(chunkMsg)
		if chunkMsg.chunk.Done {
			break
		}
		msg = cmd() // ждём следующий фрагмент
	}

	// В истории: сообщение пользователя + ответ ассистента.
	require.Equal(t, 2, len(chat.messages))
	assert.Equal(t, "user", chat.messages[0].Role)
	assert.Equal(t, "assistant", chat.messages[1].Role)
	assert.Equal(t, "Привет, мир!", chat.messages[1].Content) // фрагменты склеены
	assert.False(t, chat.loading)
	assert.False(t, chat.streaming)
}

// TestChatLLMError — ошибка LLM отображается сообщением в чате.
func TestChatLLMError(t *testing.T) {
	mock := &mockLLMClient{err: errors.New("llm: сетевая ошибка")}

	chat := NewChatPanel(mock)

	cmd := chat.SendMessage("Hello")
	require.NotNil(t, cmd)

	msg := cmd() // команда вернёт чанк с ошибкой запуска стрима
	chunkMsg, ok := msg.(llmChunkMsg)
	require.True(t, ok)
	require.Error(t, chunkMsg.chunk.Err)

	chat, _ = chat.Update(chunkMsg)

	// Ошибка добавлена как сообщение ассистента.
	require.Equal(t, 2, len(chat.messages))
	assert.Equal(t, "assistant", chat.messages[1].Role)
	assert.Contains(t, chat.messages[1].Content, "Ошибка")
	assert.False(t, chat.loading)
}

// TestChatEmptyMessage — пустое сообщение не отправляется.
func TestChatEmptyMessage(t *testing.T) {
	chat := NewChatPanel(&mockLLMClient{})

	cmd := chat.SendMessage("   ")

	assert.Nil(t, cmd)
	assert.Empty(t, chat.messages)
	assert.False(t, chat.loading)
}

// TestChatHistoryKept — история сообщений сохраняется между запросами.
func TestChatHistoryKept(t *testing.T) {
	mock := &mockLLMClient{chunks: []llm.StreamChunk{{Content: "ок"}, {Done: true}}}

	chat := NewChatPanel(mock)

	// Первый запрос.
	msg := chat.SendMessage("Первый вопрос")()
	for {
		chunkMsg, _ := msg.(llmChunkMsg)
		chat, _ = chat.Update(chunkMsg)
		if chunkMsg.chunk.Done {
			break
		}
		msg = chat.nextChunkCmd()()
	}

	// Второй запрос — история не должна затираться.
	msg = chat.SendMessage("Второй вопрос")()
	for {
		chunkMsg, _ := msg.(llmChunkMsg)
		chat, _ = chat.Update(chunkMsg)
		if chunkMsg.chunk.Done {
			break
		}
		msg = chat.nextChunkCmd()()
	}

	assert.Equal(t, 4, len(chat.messages)) // user+assistant дважды
	assert.Equal(t, "Первый вопрос", chat.messages[0].Content)
	assert.Equal(t, "Второй вопрос", chat.messages[2].Content)
}
