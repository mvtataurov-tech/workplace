package tools

import (
	"context"
	"fmt"
	"strings"

	"github.com/mvtataurov-tech/workplace/internal/app"
	"github.com/mvtataurov-tech/workplace/internal/app/agent"
	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// ContextBuilderAPI — узкий интерфейс сборщика контекста по этапу.
// Удовлетворяется *app.ContextBuilder.
type ContextBuilderAPI interface {
	BuildForStage(stage domain.Stage) ([]llm.Message, error)
}

// StoryContextBuilderAPI — узкий интерфейс сборщика контекста истории.
// Удовлетворяется *app.ContextBuilder (лимит токенов — DefaultMaxTokens,
// 8000, как у самого билдера).
type StoryContextBuilderAPI interface {
	BuildForStory(storyID string, opts ...app.ContextOptions) ([]llm.Message, error)
}

// StalkerContextBuilderAPI — узкий интерфейс лёгкой сборки контекста
// (режим «Сталкер»: история чата + файлы, без stage-артефактов).
// Удовлетворяется *app.ContextBuilder.
type StalkerContextBuilderAPI interface {
	BuildForStalkerChat(chatHistory []llm.Message, currentDir string) ([]llm.Message, error)
}

var (
	_ ContextBuilderAPI        = (*app.ContextBuilder)(nil)
	_ StoryContextBuilderAPI   = (*app.ContextBuilder)(nil)
	_ StalkerContextBuilderAPI = (*app.ContextBuilder)(nil)
)

// ContextGetTool — собранный промпт с артефактами проекта (AGENT-CTX-01):
// полезно, когда агенту нужно понять требования/архитектуру перед кодом.
// В режиме «Сталкер» (Mode) артефакты не обязательны: без аргументов
// собирается лёгкий контекст из файлов корня проекта (RootDir).
type ContextGetTool struct {
	Builder ContextBuilderAPI         // сборка по этапу
	Stories StoryContextBuilderAPI    // сборка по истории (опционально)
	Stalker StalkerContextBuilderAPI  // лёгкая сборка (опционально)
	RootDir string                    // корень проекта для режима «Сталкер»
	Mode    func() domain.ProjectMode // режим проекта (nil — production)
}

// NewContextGetTool создаёт инструмент context_get. Если builder реализует
// BuildForStory/BuildForStalkerChat, соответствующие сборки включаются
// автоматически.
func NewContextGetTool(builder ContextBuilderAPI) *ContextGetTool {
	t := &ContextGetTool{Builder: builder}
	if sb, ok := builder.(StoryContextBuilderAPI); ok {
		t.Stories = sb
	}
	if sb, ok := builder.(StalkerContextBuilderAPI); ok {
		t.Stalker = sb
	}
	return t
}

// Name — имя инструмента.
func (t *ContextGetTool) Name() string { return "context_get" }

// Description — описание для LLM.
func (t *ContextGetTool) Description() string {
	return "Возвращает собранный контекст проекта с артефактами (требования, " +
		"архитектура и т.п.) в пределах 8000 токенов. Нужен один параметр: " +
		"stage — этап жизненного цикла (epic, requirements, architecture, features, stories) " +
		"или story_id — идентификатор пользовательской истории."
}

// Parameters — JSON Schema аргументов.
func (t *ContextGetTool) Parameters() agent.Schema {
	return agent.Schema{
		Type: "object",
		Properties: map[string]*agent.Property{
			"stage":    {Type: "string", Description: "Этап жизненного цикла (epic, requirements, architecture, features, stories)"},
			"story_id": {Type: "string", Description: "Идентификатор пользовательской истории"},
		},
	}
}

// Execute собирает контекст по stage или story_id; в режиме «Сталкер»
// без аргументов — лёгкий контекст из файлов проекта (артефакты не нужны).
func (t *ContextGetTool) Execute(ctx context.Context, args map[string]any) (*agent.ToolResult, error) {
	stageStr, stageErr := argString(args, "stage")
	storyID, storyErr := argString(args, "story_id")
	hasStage := stageErr == nil && strings.TrimSpace(stageStr) != ""
	hasStory := storyErr == nil && strings.TrimSpace(storyID) != ""
	if !hasStage && !hasStory {
		if t.Mode != nil && t.Mode() == domain.ModeStalker {
			return t.stalkerContext()
		}
		return nil, fmt.Errorf("tools: context_get: нужен аргумент \"stage\" или \"story_id\"")
	}

	var (
		messages []llm.Message
		err      error
	)
	if hasStory {
		if t.Stories == nil {
			return &agent.ToolResult{
				Output:  "context_get: сборка контекста историй не настроена — используй stage",
				IsError: true,
			}, nil
		}
		// Лимит токенов (8000) — по умолчанию у самого билдера.
		messages, err = t.Stories.BuildForStory(strings.TrimSpace(storyID))
	} else {
		if t.Builder == nil {
			return nil, fmt.Errorf("tools: context_get: ContextBuilderAPI не задан")
		}
		stage, perr := domain.ParseStage(stageStr)
		if perr != nil {
			return &agent.ToolResult{
				Output: fmt.Sprintf("context_get: неизвестный этап %q (допустимы: epic, requirements, "+
					"architecture, features, stories, implementation, build)", stageStr),
				IsError: true,
			}, nil
		}
		messages, err = t.Builder.BuildForStage(stage)
	}
	if err != nil {
		return &agent.ToolResult{
			Output:  fmt.Sprintf("context_get: сборка контекста: %v", err),
			IsError: true,
		}, nil
	}

	return renderContextMessages(messages), nil
}

// stalkerContext — лёгкая сборка без stage-артефактов (режим «Сталкер»):
// контекст из файлов корня проекта, история чата пуста.
func (t *ContextGetTool) stalkerContext() (*agent.ToolResult, error) {
	if t.Stalker == nil {
		return &agent.ToolResult{
			Output:  "context_get: лёгкая сборка контекста не настроена",
			IsError: true,
		}, nil
	}
	messages, err := t.Stalker.BuildForStalkerChat(nil, t.RootDir)
	if err != nil {
		return &agent.ToolResult{
			Output:  fmt.Sprintf("context_get: сборка контекста: %v", err),
			IsError: true,
		}, nil
	}
	return renderContextMessages(messages), nil
}

// renderContextMessages — текстовое представление собранных сообщений.
func renderContextMessages(messages []llm.Message) *agent.ToolResult {
	var sb strings.Builder
	for _, m := range messages {
		fmt.Fprintf(&sb, "[%s]\n%s\n\n", m.Role, m.Content)
	}
	output := strings.TrimRight(sb.String(), "\n")
	if output == "" {
		output = "(контекст пуст — артефактов нет)"
	}
	return &agent.ToolResult{
		Output:   output,
		Metadata: map[string]any{"messages": len(messages)},
	}
}
