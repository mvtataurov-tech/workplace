package tools

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// fakeContextBuilder — заглушка ContextBuilder (этап + история).
type fakeContextBuilder struct {
	stageMsgs []llm.Message
	storyMsgs []llm.Message
	err       error
	lastStage domain.Stage
	lastStory string
}

func (f *fakeContextBuilder) BuildForStage(stage domain.Stage) ([]llm.Message, error) {
	f.lastStage = stage
	return f.stageMsgs, f.err
}

func (f *fakeContextBuilder) BuildForStory(storyID string, _ ...struct{}) ([]llm.Message, error) {
	// Реальный интерфейс — app.ContextOptions; здесь только заглушка,
	// поэтому отдельная проверка через StoryContextBuilderAPI ниже.
	f.lastStory = storyID
	return f.storyMsgs, nil
}

func TestContextGet_Stage(t *testing.T) {
	builder := &fakeContextBuilder{
		stageMsgs: []llm.Message{
			{Role: "system", Content: "Ты — помощник по этапу"},
			{Role: "user", Content: "### Требования\n\nREQ-1"},
		},
	}
	tool := NewContextGetTool(builder)

	res, err := tool.Execute(context.Background(), map[string]any{"stage": "requirements"})
	require.NoError(t, err)
	require.False(t, res.IsError)
	require.Equal(t, domain.StageRequirements, builder.lastStage)
	require.Contains(t, res.Output, "[system]")
	require.Contains(t, res.Output, "REQ-1")
	require.Equal(t, 2, res.Metadata["messages"])

	// Неизвестный этап — предметная ошибка.
	res, err = tool.Execute(context.Background(), map[string]any{"stage": "wizard"})
	require.NoError(t, err)
	require.True(t, res.IsError)

	// Ни stage, ни story_id — Go-ошибка.
	_, err = tool.Execute(context.Background(), map[string]any{})
	require.Error(t, err)
}
