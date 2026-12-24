package tools

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// fakeTasks — заглушка TaskServiceAPI.
type fakeTasks struct {
	tree        *domain.TaskTree
	created     *domain.Story
	createErr   error
	syncChanged []string
	syncErr     error
}

func (f *fakeTasks) Tree() (*domain.TaskTree, error) { return f.tree, nil }

func (f *fakeTasks) CreateStory(st *domain.Story) error {
	if f.createErr != nil {
		return f.createErr
	}
	// Как настоящий TaskService: проверяет родителя и создаёт ветку.
	st.Branch = domain.BranchForStory(st.ID)
	f.created = st
	return nil
}

func (f *fakeTasks) SyncStatuses() ([]string, error) { return f.syncChanged, f.syncErr }

// --- task_tree (AGENT-TASK-01) ---------------------------------------------------------------

func TestTaskTree_Tool(t *testing.T) {
	tree := &domain.TaskTree{
		EpicID:    "epic_001",
		EpicTitle: "Платформа",
		Features: []*domain.FeatureNode{{
			Feature: domain.Feature{ID: "feature_auth", Title: "Авторизация"},
			Stories: []*domain.Story{
				{ID: "story_login", ParentID: "feature_auth", Title: "Логин", Status: domain.TaskInProgress, Branch: "feature/story_login"},
			},
		}},
	}
	tool := NewTaskTreeTool(&fakeTasks{tree: tree})

	res, err := tool.Execute(context.Background(), map[string]any{})
	require.NoError(t, err)
	require.False(t, res.IsError)

	// Структурированный JSON для парсинга LLM.
	var out treeJSON
	require.NoError(t, json.Unmarshal([]byte(res.Output), &out))
	require.Equal(t, "epic_001", out.EpicID)
	require.Len(t, out.Features, 1)
	require.Equal(t, "feature_auth", out.Features[0].ID)
	require.Equal(t, domain.TaskInProgress, out.Features[0].Status) // эффективный: история в работе
	require.Len(t, out.Features[0].Stories, 1)
	require.Equal(t, "story_login", out.Features[0].Stories[0].ID)
	require.Equal(t, 1, res.Metadata["stories"])
}

// --- task_create_story (AGENT-TASK-02) ----------------------------------------------------------

func TestTaskCreateStory_Tool(t *testing.T) {
	tasks := &fakeTasks{}
	tool := NewTaskCreateStoryTool(tasks)

	res, err := tool.Execute(context.Background(), map[string]any{
		"feature_id": "feature_auth",
		"title":      "Как пользователь, вхожу по логину и паролю",
	})
	require.NoError(t, err)
	require.False(t, res.IsError)

	// ID сгенерирован из заголовка (слаг), ветка проставлена сервисом.
	require.NotNil(t, tasks.created)
	require.True(t, len(tasks.created.ID) > len("story_"))
	require.Equal(t, "feature_auth", tasks.created.ParentID)
	require.Equal(t, domain.BranchForStory(tasks.created.ID), tasks.created.Branch)

	var out map[string]string
	require.NoError(t, json.Unmarshal([]byte(res.Output), &out))
	require.Equal(t, tasks.created.ID, out["id"])
	require.NotEmpty(t, out["branch"])

	// Явный ID.
	res, err = tool.Execute(context.Background(), map[string]any{
		"feature_id": "feature_auth",
		"title":      "Выход",
		"id":         "story_logout",
	})
	require.NoError(t, err)
	require.Equal(t, "story_logout", tasks.created.ID)

	// Пустой feature_id — предметная ошибка.
	res, err = tool.Execute(context.Background(), map[string]any{"title": "x"})
	require.NoError(t, err)
	require.True(t, res.IsError)

	// Отсутствует title — Go-ошибка.
	_, err = tool.Execute(context.Background(), map[string]any{"feature_id": "f"})
	require.Error(t, err)
}

// --- task_sync (AGENT-TASK-03) --------------------------------------------------------------------

func TestTaskSync_Tool(t *testing.T) {
	tasks := &fakeTasks{syncChanged: []string{"story_login", "story_logout"}}
	tool := NewTaskSyncTool(tasks)

	res, err := tool.Execute(context.Background(), map[string]any{})
	require.NoError(t, err)
	require.False(t, res.IsError)

	var out struct {
		Changed []string `json:"changed"`
	}
	require.NoError(t, json.Unmarshal([]byte(res.Output), &out))
	require.Equal(t, []string{"story_login", "story_logout"}, out.Changed)
	require.Equal(t, 2, res.Metadata["changed"])

	// Частичный сбой — changed + warnings.
	tasks.syncErr = context.DeadlineExceeded
	res, err = tool.Execute(context.Background(), map[string]any{})
	require.NoError(t, err)
	require.False(t, res.IsError)
	require.Contains(t, res.Output, "warnings")

	// Полный сбой — предметная ошибка.
	tasks.syncChanged = nil
	res, err = tool.Execute(context.Background(), map[string]any{})
	require.NoError(t, err)
	require.True(t, res.IsError)
}
