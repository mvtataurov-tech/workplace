package tools

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/app"
	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// fakeContextBuilder — заглушка ContextBuilder (этап + история).
// Удовлетворяет и ContextBuilderAPI, и StoryContextBuilderAPI.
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

func (f *fakeContextBuilder) BuildForStory(storyID string, _ ...app.ContextOptions) ([]llm.Message, error) {
	f.lastStory = storyID
	return f.storyMsgs, nil
}

var (
	_ ContextBuilderAPI      = (*fakeContextBuilder)(nil)
	_ StoryContextBuilderAPI = (*fakeContextBuilder)(nil)
)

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

func TestContextGet_Story(t *testing.T) {
	builder := &fakeContextBuilder{
		storyMsgs: []llm.Message{
			{Role: "system", Content: "Ты — разработчик"},
			{Role: "user", Content: "### История: Логин\n\nКак пользователь..."},
		},
	}
	tool := NewContextGetTool(builder) // Stories подхватывается type assertion'ом
	require.NotNil(t, tool.Stories)

	res, err := tool.Execute(context.Background(), map[string]any{"story_id": "story_login"})
	require.NoError(t, err)
	require.False(t, res.IsError)
	require.Equal(t, "story_login", builder.lastStory)
	require.Contains(t, res.Output, "Ты — разработчик")

	// Сборка историй не настроена (только этап) — предметная ошибка.
	stageOnly := &stageOnlyBuilder{}
	tool2 := NewContextGetTool(stageOnly)
	res, err = tool2.Execute(context.Background(), map[string]any{"story_id": "story_login"})
	require.NoError(t, err)
	require.True(t, res.IsError)
}

// stageOnlyBuilder — билдер только для этапов (без BuildForStory).
type stageOnlyBuilder struct{}

func (b *stageOnlyBuilder) BuildForStage(stage domain.Stage) ([]llm.Message, error) {
	return nil, nil
}

// TestContextGet_StalkerMode — в режиме «Сталкер» context_get не требует
// stage/story-артефактов: без аргументов собирается лёгкий контекст.
func TestContextGet_StalkerMode(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o644))

	tool := NewContextGetTool(app.NewContextBuilder(nil))
	require.NotNil(t, tool.Stalker, "лёгкая сборка подхватывается type assertion'ом")
	tool.RootDir = dir
	tool.Mode = func() domain.ProjectMode { return domain.ModeStalker }

	res, err := tool.Execute(context.Background(), map[string]any{})
	require.NoError(t, err)
	require.False(t, res.IsError)
	require.Contains(t, res.Output, "Сталкер")
	require.Contains(t, res.Output, "package main")

	// Production (nil-провайдер) без аргументов — прежняя ошибка.
	tool.Mode = nil
	_, err = tool.Execute(context.Background(), map[string]any{})
	require.Error(t, err)

	// Сталкер без настроенной лёгкой сборки — предметная ошибка.
	tool.Mode = func() domain.ProjectMode { return domain.ModeStalker }
	tool.Stalker = nil
	res, err = tool.Execute(context.Background(), map[string]any{})
	require.NoError(t, err)
	require.True(t, res.IsError)
}
