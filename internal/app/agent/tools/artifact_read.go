package tools

import (
	"context"
	"errors"
	"fmt"

	"github.com/mvtataurov-tech/workplace/internal/app/agent"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/storage"
)

// ArtifactReadTool — содержимое артефакта по идентификатору (AGENT-ART-02).
type ArtifactReadTool struct {
	Store ArtifactStoreAPI
}

// NewArtifactReadTool создаёт инструмент artifact_read.
func NewArtifactReadTool(store ArtifactStoreAPI) *ArtifactReadTool {
	return &ArtifactReadTool{Store: store}
}

// Name — имя инструмента.
func (t *ArtifactReadTool) Name() string { return "artifact_read" }

// Description — описание для LLM.
func (t *ArtifactReadTool) Description() string {
	return "Возвращает содержимое артефакта проекта по идентификатору: " +
		"заголовок, тип, статус и тело в Markdown."
}

// Parameters — JSON Schema аргументов.
func (t *ArtifactReadTool) Parameters() agent.Schema {
	return agent.Schema{
		Type: "object",
		Properties: map[string]*agent.Property{
			"id": {Type: "string", Description: "Идентификатор артефакта (например, epic_001)"},
		},
		Required: []string{"id"},
	}
}

// Execute загружает и возвращает артефакт.
func (t *ArtifactReadTool) Execute(ctx context.Context, args map[string]any) (*agent.ToolResult, error) {
	id, err := argString(args, "id")
	if err != nil {
		return nil, err
	}
	if t.Store == nil {
		return nil, fmt.Errorf("tools: artifact_read: ArtifactStoreAPI не задан")
	}

	artifact, err := t.Store.Load(id)
	if err != nil {
		msg := fmt.Sprintf("artifact_read: %v", err)
		if errors.Is(err, storage.ErrNotFound) {
			msg = fmt.Sprintf("artifact_read: артефакт %q не найден — список доступных: artifact_list", id)
		}
		return &agent.ToolResult{Output: msg, IsError: true}, nil
	}

	output := fmt.Sprintf("# %s\n\nid: %s\ntype: %s\nstatus: %s\n\n%s",
		artifact.Title, artifact.ID, artifact.Type, artifact.Status, artifact.Content)
	return &agent.ToolResult{
		Output: output,
		Metadata: map[string]any{
			"id":     artifact.ID,
			"type":   string(artifact.Type),
			"status": string(artifact.Status),
		},
	}, nil
}
