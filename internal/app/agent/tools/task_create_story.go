package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/mvtataurov-tech/workplace/internal/app/agent"
	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// slugify превращает заголовок в идентификатор: нижний регистр, не-[a-z0-9]
// заменяется на «_», служебные подчёркивания по краям убираются.
func slugify(title string) string {
	var sb strings.Builder
	prevUnderscore := false
	for _, r := range strings.ToLower(strings.TrimSpace(title)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			sb.WriteRune(r)
			prevUnderscore = false
		default:
			if !prevUnderscore {
				sb.WriteByte('_')
				prevUnderscore = true
			}
		}
	}
	return strings.Trim(sb.String(), "_")
}

// TaskCreateStoryTool — создание истории + feature-ветки (AGENT-TASK-02)
// через TaskService.CreateStory.
type TaskCreateStoryTool struct {
	Tasks TaskServiceAPI
}

// NewTaskCreateStoryTool создаёт инструмент task_create_story.
func NewTaskCreateStoryTool(tasks TaskServiceAPI) *TaskCreateStoryTool {
	return &TaskCreateStoryTool{Tasks: tasks}
}

// Name — имя инструмента.
func (t *TaskCreateStoryTool) Name() string { return "task_create_story" }

// Description — описание для LLM.
func (t *TaskCreateStoryTool) Description() string {
	return "Создаёт пользовательскую историю в указанной фиче и feature-ветку git. " +
		"Параметры: feature_id — идентификатор родительской фичи; title — заголовок истории; " +
		"id — идентификатор истории (необязательно, генерируется из заголовка)."
}

// Parameters — JSON Schema аргументов.
func (t *TaskCreateStoryTool) Parameters() agent.Schema {
	return agent.Schema{
		Type: "object",
		Properties: map[string]*agent.Property{
			"feature_id": {Type: "string", Description: "Идентификатор родительской фичи"},
			"title":      {Type: "string", Description: "Заголовок истории"},
			"id":         {Type: "string", Description: "Идентификатор истории (необязательно)"},
		},
		Required: []string{"feature_id", "title"},
	}
}

// Execute создаёт историю.
func (t *TaskCreateStoryTool) Execute(ctx context.Context, args map[string]any) (*agent.ToolResult, error) {
	// Отсутствующий/пустой feature_id — предметная ошибка (ниже), а не Go-ошибка.
	featureID, _ := argString(args, "feature_id")
	title, err := argString(args, "title")
	if err != nil {
		return nil, err
	}
	if t.Tasks == nil {
		return nil, fmt.Errorf("tools: task_create_story: TaskServiceAPI не задан")
	}
	if strings.TrimSpace(featureID) == "" || strings.TrimSpace(title) == "" {
		return &agent.ToolResult{
			Output:  "task_create_story: пусты feature_id или title",
			IsError: true,
		}, nil
	}

	// ID истории: явный (только safe-символы) или слаг из заголовка.
	id := ""
	if s, e := argString(args, "id"); e == nil {
		id = strings.TrimSpace(s)
	}
	if id == "" {
		slug := slugify(title)
		if slug == "" || !unicode.IsLetter(rune(slug[0])) && !(slug[0] >= '0' && slug[0] <= '9') {
			slug = fmt.Sprintf("%d", time.Now().Unix())
		}
		id = "story_" + slug
	} else if verr := validateArtifactID(id); verr != nil {
		return &agent.ToolResult{Output: fmt.Sprintf("task_create_story: %v", verr), IsError: true}, nil
	}

	st := &domain.Story{
		ID:       id,
		ParentID: strings.TrimSpace(featureID),
		Title:    strings.TrimSpace(title),
	}
	if err := t.Tasks.CreateStory(st); err != nil {
		return &agent.ToolResult{
			Output:  fmt.Sprintf("task_create_story: %v", err),
			IsError: true,
		}, nil
	}

	// TaskService заполняет st.Branch при успехе (feature-ветка создана).
	out, _ := json.Marshal(map[string]string{
		"id":     st.ID,
		"title":  st.Title,
		"branch": st.Branch,
	})
	return &agent.ToolResult{
		Output:   string(out),
		Metadata: map[string]any{"id": st.ID, "branch": st.Branch},
	}, nil
}
