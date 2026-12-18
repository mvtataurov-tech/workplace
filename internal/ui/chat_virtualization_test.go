package ui

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// fillHistory наполняет модель историей из n сообщений (детерминированные
// содержимые «msg-NNN» для точечных проверок вхождения).
func fillHistory(n int) ChatModel {
	chat := NewChatPanel(&mockLLMClient{})
	for i := 0; i < n; i++ {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		chat.messages = append(chat.messages, llm.Message{
			Role:    role,
			Content: fmt.Sprintf("msg-%03d", i),
		})
	}
	return chat
}

// =====================================================================
// Виртуализация рендеринга истории чата.
// =====================================================================

// TestChatViewTruncatesLongHistory — при истории длиннее MaxRenderedMessages
// стилизуются только последние N сообщений, сверху показывается заглушка,
// а сообщения за лимит в вывод не попадают.
func TestChatViewTruncatesLongHistory(t *testing.T) {
	chat := fillHistory(200)

	// Высота 300 строк: вьюпорт (≈295 строк) шире окна виртуализации,
	// поэтому срез определяется именно лимитом MaxRenderedMessages.
	view := chat.View("Этап", 100, 300, false)

	// Заглушка усечённой истории присутствует и указывает реальные числа.
	assert.Contains(t, view, "Показаны последние")
	assert.Contains(t, view, fmt.Sprintf("из %d сообщений", 200))

	// Граница окна: последние 50 сообщений (индексы 150..199) отрендерены,
	// всё, что выше — усечено.
	assert.Contains(t, view, "msg-150", "первое сообщение окна виртуализации")
	assert.Contains(t, view, "msg-199", "последнее сообщение истории")
	assert.NotContains(t, view, "msg-149", "сообщения за лимит не рендерятся")
	assert.NotContains(t, view, "msg-000", "начало истории усечено")
}

// TestChatViewShortHistoryNoHint — история короче лимита: заглушки нет,
// все сообщения на месте (регресс «виртуализация ломает обычный чат»).
func TestChatViewShortHistoryNoHint(t *testing.T) {
	chat := fillHistory(10)

	view := chat.View("Этап", 100, 300, false)

	assert.NotContains(t, view, "Показаны последние", "заглушка не нужна")
	assert.Contains(t, view, "msg-000")
	assert.Contains(t, view, "msg-009")
}

// TestChatViewCustomRenderLimit — SetMaxRenderedMessages переопределяет лимит.
func TestChatViewCustomRenderLimit(t *testing.T) {
	chat := fillHistory(100)
	chat.SetMaxRenderedMessages(5)

	view := chat.View("Этап", 100, 300, false)

	assert.Contains(t, view, "msg-095")
	assert.Contains(t, view, "msg-099")
	assert.NotContains(t, view, "msg-094")
}

// TestChatViewSendOverLongHistory — отправка нового сообщения поверх
// длинной истории не сломана: сообщение добавляется в историю и видно
// в выводе (последнее окно виртуализации).
func TestChatViewSendOverLongHistory(t *testing.T) {
	mock := &mockLLMClient{chunks: []llm.StreamChunk{{Content: "ответ"}, {Done: true}}}
	chat := fillHistory(198)
	chat.client = mock

	cmd := chat.SendMessage("Новый вопрос")
	require.NotNil(t, cmd)
	assert.True(t, chat.loading)

	// Прокручиваем поток до конца.
	msg := cmd()
	for {
		chunkMsg, ok := msg.(llmChunkMsg)
		require.True(t, ok)
		chat, cmd = chat.Update(chunkMsg)
		if chunkMsg.chunk.Done {
			break
		}
		msg = cmd()
	}

	// История выросла на два сообщения (user + assistant) и содержит новый обмен.
	require.Equal(t, 200, len(chat.messages))
	assert.Equal(t, "Новый вопрос", chat.messages[198].Content)
	assert.Equal(t, "ответ", chat.messages[199].Content)

	// И в выводе видны свежие сообщения и заглушка усечения.
	view := chat.View("Этап", 100, 300, false)
	assert.Contains(t, view, "Новый вопрос")
	assert.Contains(t, view, "ответ")
	assert.Contains(t, view, "Показаны последние")
}

// =====================================================================
// Бенчмарки: рендеринг кадра чата с 200 сообщениями.
// DoD: < 5мс на кадр — при виртуализации стилизуются только 50 сообщений.
// Высота кадра велика (300), чтобы единственным ограничителем была
// именно виртуализация, а не вьюпорт.
// Запуск: go test -bench=BenchmarkChatView -benchtime=200x ./internal/ui/
// =====================================================================

func BenchmarkChatView200Messages(b *testing.B) {
	chat := fillHistory(200)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = chat.View("Этап", 100, 300, true)
	}
}

// BenchmarkChatView200MessagesNoVirtualization — контрольный замер без
// виртуализации (лимит = размер истории): показывает выигрыш оптимизации.
func BenchmarkChatView200MessagesNoVirtualization(b *testing.B) {
	chat := fillHistory(200)
	chat.SetMaxRenderedMessages(len(chat.messages))

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = chat.View("Этап", 100, 300, true)
	}
}
