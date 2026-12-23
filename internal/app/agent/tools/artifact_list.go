package tools

import (
	"context"
	"fmt"
	"strings"

	"github.com/mvtataurov-tech/workplace/internal/app/agent"
	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/storage"
)

// ArtifactStoreAPI — узкий интерфейс хранилища артефактов.
// Удовлетворяется *storage.FileStore.
type ArtifactStoreAPI interface {
	Save(artifact *domain.Artifact) error
	Load(id string) (*domain.Artifact, error)
	ListByStage(stage domain.Stage) ([]*domain.Artifact, error)
}

var _ ArtifactStoreAPI = (*storage.FileStore)(nil)

// ArtifactListTool — список артефактов хранилища (AGENT-ART-01).
type ArtifactListTool struct {
	Store ArtifactStoreAPI
}

// NewArtifactListTool создаёт инструмент artifact_list.
func NewArtifactListTool(store ArtifactStoreAPI) *ArtifactListTool {
	return &ArtifactListTool{Store: store}
}

// Name — имя инструмента.
func (t *ArtifactListTool) Name() string { return "artifact_list" }

// Description — описание для LLM.
func (t *ArtifactListTool) Description() string {
	return "Возвращает список артефактов проекта (id, тип, статус, заголовок). " +
		"Параметры: stage — этап жизненного цикла (необязательно; без него возвращаются все этапы)."
}

// Parameters — JSON Schema аргументов.
func (t *ArtifactListTool) Parameters() agent.Schema {
	return agent.Schema{
		Type: "object",
		Properties: map[string]*agent.Property{
			"stage": {Type: "string", Description: "Этап жизненного цикла (необязательно)"},
		},
	}
}

// Execute возвращает список артефактов этапа или всех этапов.
func (t *ArtifactListTool) Execute(ctx context.Context, args map[string]any) (*agent.ToolResult, error) {
	if t.Store == nil {
		return nil, fmt.Errorf("tools: artifact_list: ArtifactStoreAPI не задан")
	}

	var stages []domain.Stage
	if s, e := argString(args, "stage"); e == nil && strings.TrimSpace(s) != "" {
		stage, perr := domain.ParseStage(s)
		if perr != nil {
			return &agent.ToolResult{
				Output: fmt.Sprintf("artifact_list: неизвестный этап %q (допустимы: epic, requirements, "+
					"architecture, features, stories, implementation, build)", s),
				IsError: true,
			}, nil
		}
		stages = []domain.Stage{stage}
	} else {
		stages = domain.AllStages
	}

	var lines []string
	seen := map[string]bool{}
	for _, stage := range stages {
		artifacts, err := t.Store.ListByStage(stage)
		if err != nil {
			return &agent.ToolResult{
				Output:  fmt.Sprintf("artifact_list: чтение этапа %q: %v", stage, err),
				IsError: true,
			}, nil
		}
		for _, a := range artifacts {
			if seen[a.ID] {
				continue // дубли между этапами исключены
			}
			seen[a.ID] = true
			lines = append(lines, fmt.Sprintf("%s | %s | %s | %s", a.ID, a.Type, a.Status, a.Title))
		}
	}

	output := strings.Join(lines, "\n")
	if output == "" {
		output = "(артефактов нет)"
	}
	return &agent.ToolResult{
		Output:   output,
		Metadata: map[string]any{"count": len(lines)},
	}, nil
}
