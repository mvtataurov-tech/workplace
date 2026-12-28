package tools

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/mvtataurov-tech/workplace/internal/app"
	"github.com/mvtataurov-tech/workplace/internal/app/agent"
	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// TaskServiceAPI — узкий интерфейс таск-трекера агента.
// Удовлетворяется *app.TaskService.
type TaskServiceAPI interface {
	Tree() (*domain.TaskTree, error)
	CreateStory(st *domain.Story) error
	SyncStatuses() ([]string, error)
}

var _ TaskServiceAPI = (*app.TaskService)(nil)

// --- JSON-представление дерева (структурированный вывод для LLM) --------------

type treeStoryJSON struct {
	ID     string            `json:"id"`
	Title  string            `json:"title"`
	Status domain.TaskStatus `json:"status"`
	Branch string            `json:"branch,omitempty"`
}

type treeFeatureJSON struct {
	ID      string            `json:"id"`
	Title   string            `json:"title"`
	Status  domain.TaskStatus `json:"status"` // эффективный (выводится из историй)
	Stories []treeStoryJSON   `json:"stories,omitempty"`
}

type treeJSON struct {
	EpicID    string            `json:"epic_id"`
	EpicTitle string            `json:"epic_title"`
	Features  []treeFeatureJSON `json:"features"`
}

// TaskTreeTool — дерево Epic → Feature → Story (AGENT-TASK-01).
type TaskTreeTool struct {
	Tasks TaskServiceAPI
}

// NewTaskTreeTool создаёт инструмент task_tree.
func NewTaskTreeTool(tasks TaskServiceAPI) *TaskTreeTool {
	return &TaskTreeTool{Tasks: tasks}
}

// Name — имя инструмента.
func (t *TaskTreeTool) Name() string { return "task_tree" }

// Description — описание для LLM.
func (t *TaskTreeTool) Description() string {
	return "Возвращает дерево задач проекта (Epic → Feature → Story) в JSON: " +
		"идентификаторы, заголовки, статусы и ветки историй."
}

// Parameters — JSON Schema аргументов (аргументов нет).
func (t *TaskTreeTool) Parameters() agent.Schema {
	return agent.Schema{Type: "object"}
}

// Execute собирает дерево задач.
func (t *TaskTreeTool) Execute(ctx context.Context, args map[string]any) (*agent.ToolResult, error) {
	if t.Tasks == nil {
		return nil, fmt.Errorf("tools: task_tree: TaskServiceAPI не задан")
	}

	tree, err := t.Tasks.Tree()
	if err != nil {
		return &agent.ToolResult{
			Output:  fmt.Sprintf("task_tree: чтение дерева задач: %v", err),
			IsError: true,
		}, nil
	}

	out := treeJSON{EpicID: tree.EpicID, EpicTitle: tree.EpicTitle, Features: []treeFeatureJSON{}}
	storiesTotal := 0
	for _, node := range tree.Features {
		fj := treeFeatureJSON{
			ID:     node.ID,
			Title:  node.Title,
			Status: node.EffectiveStatus(),
		}
		for _, st := range node.Stories {
			storiesTotal++
			fj.Stories = append(fj.Stories, treeStoryJSON{
				ID:     st.ID,
				Title:  st.Title,
				Status: st.Status,
				Branch: st.Branch,
			})
		}
		out.Features = append(out.Features, fj)
	}

	data, merr := json.MarshalIndent(out, "", "  ")
	if merr != nil {
		return &agent.ToolResult{
			Output:  fmt.Sprintf("task_tree: сериализация дерева: %v", merr),
			IsError: true,
		}, nil
	}
	return &agent.ToolResult{
		Output: string(data),
		Metadata: map[string]any{
			"features": len(out.Features),
			"stories":  storiesTotal,
		},
	}, nil
}
