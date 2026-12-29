package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

func joinMessages(msgs []llm.Message) string {
	var sb strings.Builder
	for _, m := range msgs {
		sb.WriteString(m.Content)
		sb.WriteByte('\n')
	}
	return sb.String()
}

func TestBuildForStalkerChat(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "other.go"), []byte("package main\nvar x = 1\n"), 0o644))

	// nil-хранилище: сборка не должна обращаться к stage-артефактам.
	b := NewContextBuilder(nil)
	history := []llm.Message{
		{Role: "system", Content: "служебное — пропускается"},
		{Role: "user", Content: "Посмотри main.go и предложи правку"},
		{Role: "assistant", Content: "Смотрю."},
	}
	msgs, err := b.BuildForStalkerChat(history, dir)
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(msgs), 3)

	assert.Equal(t, "system", msgs[0].Role)
	assert.Contains(t, msgs[0].Content, "Сталкер")

	// История — в конце и в хронологическом порядке, без system-сообщений.
	// Сообщения чата — данные: обёрнуты в <user_data> (prompt injection guard).
	assert.Equal(t, "user", msgs[len(msgs)-2].Role)
	assert.Equal(t, wrapUserData(history[1].Content), msgs[len(msgs)-2].Content)
	assert.Equal(t, wrapUserData(history[2].Content), msgs[len(msgs)-1].Content)
	assert.NotContains(t, joinMessages(msgs), "служебное")

	// Файлы проекта включены; упомянутый main.go идёт раньше other.go.
	joined := joinMessages(msgs)
	assert.Contains(t, joined, "func main()")
	assert.Less(t, strings.Index(joined, "// filename: main.go"), strings.Index(joined, "// filename: other.go"))

	rep := b.LastReport()
	require.Len(t, rep.Sections, 2)
	assert.Equal(t, "chat", rep.Sections[0].Name)
	assert.Equal(t, ModeFull, rep.Sections[0].Mode)
	assert.LessOrEqual(t, rep.UsedTokens, rep.MaxTokens)
}

func TestBuildForStalkerChatBudget(t *testing.T) {
	b := NewContextBuilder(nil)
	// Бюджет пересчитан под guard-инструкцию и обёртку <user_data>
	// в системном промпте и сообщениях чата.
	b.SetMaxTokens(600)
	long := strings.Repeat("слово ", 100) // заведомо больше бюджета истории
	history := []llm.Message{
		{Role: "user", Content: long},
		{Role: "assistant", Content: "короткий ответ"},
	}
	msgs, err := b.BuildForStalkerChat(history, t.TempDir())
	require.NoError(t, err)

	// Последнее сообщение включается всегда; старое отброшено бюджетом.
	assert.Equal(t, wrapUserData("короткий ответ"), msgs[len(msgs)-1].Content)
	for _, m := range msgs {
		assert.NotEqual(t, long, m.Content)
	}
	assert.Equal(t, ModeTruncated, b.LastReport().Sections[0].Mode)

	total := 0
	for _, m := range msgs {
		total += RuneTokenizer{}.Count(m.Content)
	}
	assert.LessOrEqual(t, total, 600)
}

func TestBuildForStalkerChatLastMessageTruncated(t *testing.T) {
	b := NewContextBuilder(nil)
	b.SetMaxTokens(600) // системный промпт (с guard-инструкцией) съедает почти весь бюджет
	history := []llm.Message{{Role: "user", Content: strings.Repeat("длинный текст ", 50)}}
	msgs, err := b.BuildForStalkerChat(history, t.TempDir())
	require.NoError(t, err)
	require.Len(t, msgs, 2) // system + обрезанное последнее сообщение
	assert.Contains(t, msgs[1].Content, textMarker)
}

func TestBuildForStalkerChatEmpty(t *testing.T) {
	b := NewContextBuilder(nil)
	msgs, err := b.BuildForStalkerChat(nil, filepath.Join(t.TempDir(), "нет_такой"))
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	assert.Equal(t, "system", msgs[0].Role)

	rep := b.LastReport()
	assert.Equal(t, ModeOmitted, rep.Sections[0].Mode) // chat
	assert.Equal(t, ModeOmitted, rep.Sections[1].Mode) // code
}
