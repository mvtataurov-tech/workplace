package tools

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/storage"
)

// --- artifact_write (AGENT-ART-03) --------------------------------------------------------

func TestArtifactWrite_Tool(t *testing.T) {
	store := storage.NewFileStore(t.TempDir())
	tool := NewArtifactWriteTool(store)

	// Запись с автогенерацией ID ({type}_{timestamp}).
	res, err := tool.Execute(context.Background(), map[string]any{
		"type":    "story",
		"title":   "Логин пользователя",
		"content": "# Тело истории\n\nКак пользователь, вхожу в систему.",
	})
	require.NoError(t, err)
	require.False(t, res.IsError)

	id, ok := res.Metadata["id"].(string)
	require.True(t, ok)
	require.True(t, strings.HasPrefix(id, "story_"), "ID %q должен начинаться со story_", id)
	require.Equal(t, "stories", res.Metadata["stage"])

	// Явный ID.
	res, err = tool.Execute(context.Background(), map[string]any{
		"id":      "epic_001",
		"type":    "EPIC", // регистронезависимо (domain.ParseArtifactType)
		"title":   "Платформа",
		"content": "Описание эпика",
	})
	require.NoError(t, err)
	require.Equal(t, "epic_001", res.Metadata["id"])

	// Отсутствует type — Go-ошибка.
	_, err = tool.Execute(context.Background(), map[string]any{"title": "x", "content": "y"})
	require.Error(t, err)
}

func TestArtifactWrite_PathTraversal(t *testing.T) {
	store := storage.NewFileStore(t.TempDir())
	tool := NewArtifactWriteTool(store)

	for _, evilID := range []string{"../../etc/passwd", "a/b", ".hidden", ".."} {
		res, err := tool.Execute(context.Background(), map[string]any{
			"id":      evilID,
			"type":    "story",
			"title":   "evil",
			"content": "payload",
		})
		require.NoError(t, err)
		require.True(t, res.IsError, "ID %q должен отклоняться", evilID)
		require.Contains(t, res.Output, "недопустимый идентификатор")
	}

	// Файл-жертва не появился.
	_, err := store.Load("../../etc/passwd")
	require.Error(t, err)
}

func TestArtifactWrite_UnknownType(t *testing.T) {
	store := storage.NewFileStore(t.TempDir())
	tool := NewArtifactWriteTool(store)

	res, err := tool.Execute(context.Background(), map[string]any{
		"type":    "wizard",
		"title":   "x",
		"content": "y",
	})
	require.NoError(t, err)
	require.True(t, res.IsError)
	require.Contains(t, res.Output, "неизвестный тип")
}

// --- artifact_read (AGENT-ART-02) -----------------------------------------------------------

func TestArtifactRead_Tool(t *testing.T) {
	store := storage.NewFileStore(t.TempDir())
	writeTool := NewArtifactWriteTool(store)

	_, err := writeTool.Execute(context.Background(), map[string]any{
		"id":      "req_001",
		"type":    "requirement",
		"title":   "Требование А",
		"content": "Система должна работать быстро.",
	})
	require.NoError(t, err)

	tool := NewArtifactReadTool(store)
	res, err := tool.Execute(context.Background(), map[string]any{"id": "req_001"})
	require.NoError(t, err)
	require.False(t, res.IsError)
	require.Contains(t, res.Output, "Требование А")
	require.Contains(t, res.Output, "Система должна работать быстро.")
	require.Equal(t, "requirement", res.Metadata["type"])

	// Не найден — понятное сообщение.
	res, err = tool.Execute(context.Background(), map[string]any{"id": "nope"})
	require.NoError(t, err)
	require.True(t, res.IsError)
	require.Contains(t, res.Output, "не найден")

	// Отсутствует id — Go-ошибка.
	_, err = tool.Execute(context.Background(), map[string]any{})
	require.Error(t, err)
}

// --- artifact_list (AGENT-ART-01) -------------------------------------------------------------

func TestArtifactList_Tool(t *testing.T) {
	store := storage.NewFileStore(t.TempDir())
	writeTool := NewArtifactWriteTool(store)
	for _, tc := range []struct{ id, typ string }{
		{"req_001", "requirement"},
		{"arch_001", "architecture"},
	} {
		_, err := writeTool.Execute(context.Background(), map[string]any{
			"id": tc.id, "type": tc.typ, "title": "T " + tc.id, "content": "C",
		})
		require.NoError(t, err)
	}

	tool := NewArtifactListTool(store)

	// Фильтр по этапу.
	res, err := tool.Execute(context.Background(), map[string]any{"stage": "requirements"})
	require.NoError(t, err)
	require.False(t, res.IsError)
	require.Contains(t, res.Output, "req_001")
	require.NotContains(t, res.Output, "arch_001")

	// Без stage — все этапы.
	res, err = tool.Execute(context.Background(), map[string]any{})
	require.NoError(t, err)
	require.Contains(t, res.Output, "req_001")
	require.Contains(t, res.Output, "arch_001")

	// Неизвестный этап — предметная ошибка.
	res, err = tool.Execute(context.Background(), map[string]any{"stage": "wizard"})
	require.NoError(t, err)
	require.True(t, res.IsError)
}
