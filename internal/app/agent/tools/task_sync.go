package tools

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/mvtataurov-tech/workplace/internal/app/agent"
)

// TaskSyncTool — синхронизация статусов историй с PR (AGENT-TASK-03)
// через TaskService.SyncStatuses: MERGED → done, OPEN → in_progress.
type TaskSyncTool struct {
	Tasks TaskServiceAPI
}

// NewTaskSyncTool создаёт инструмент task_sync.
func NewTaskSyncTool(tasks TaskServiceAPI) *TaskSyncTool {
	return &TaskSyncTool{Tasks: tasks}
}

// Name — имя инструмента.
func (t *TaskSyncTool) Name() string { return "task_sync" }

// Description — описание для LLM.
func (t *TaskSyncTool) Description() string {
	return "Синхронизирует статусы историй с pull request'ами их веток " +
		"(MERGED → done, OPEN → in_progress). Возвращает JSON со списком изменённых историй."
}

// Parameters — JSON Schema аргументов (аргументов нет).
func (t *TaskSyncTool) Parameters() agent.Schema {
	return agent.Schema{Type: "object"}
}

// Execute запускает синхронизацию.
func (t *TaskSyncTool) Execute(ctx context.Context, args map[string]any) (*agent.ToolResult, error) {
	if t.Tasks == nil {
		return nil, fmt.Errorf("tools: task_sync: TaskServiceAPI не задан")
	}

	changed, err := t.Tasks.SyncStatuses()
	if changed == nil {
		changed = []string{}
	}
	// Полная неудача (ничего не изменено) — предметная ошибка.
	if err != nil && len(changed) == 0 {
		return &agent.ToolResult{
			Output:  fmt.Sprintf("task_sync: синхронизация: %v", err),
			IsError: true,
		}, nil
	}

	out := map[string]any{"changed": changed}
	if err != nil {
		// Частичный сбой: изменённые истории есть, ошибки по отдельным — в warnings.
		out["warnings"] = err.Error()
	}
	data, _ := json.Marshal(out)
	return &agent.ToolResult{
		Output:   string(data),
		Metadata: map[string]any{"changed": len(changed)},
	}, nil
}
