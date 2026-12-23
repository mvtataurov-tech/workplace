package tools

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/mvtataurov-tech/workplace/internal/app/agent"
	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// artifactIDRe — допустимый идентификатор артефакта: латиница в нижнем
// регистре, цифры, «_» и «-», начинается с буквы или цифры. Разделители
// путей и точки запрещены — защита от path traversal (AGENT-SEC-01).
var artifactIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

// validateArtifactID проверяет идентификатор артефакта.
func validateArtifactID(id string) error {
	if !artifactIDRe.MatchString(id) {
		return fmt.Errorf("tools: артефакт %q: недопустимый идентификатор "+
			"(допустимы a-z, 0-9, «_», «-»; начинается с буквы или цифры)", id)
	}
	return nil
}

// ArtifactWriteTool — сохранение артефакта (AGENT-ART-03). ID автогенерируется
// в формате {type}_{timestamp}, если не указан.
type ArtifactWriteTool struct {
	Store ArtifactStoreAPI
}

// NewArtifactWriteTool создаёт инструмент artifact_write.
func NewArtifactWriteTool(store ArtifactStoreAPI) *ArtifactWriteTool {
	return &ArtifactWriteTool{Store: store}
}

// Name — имя инструмента.
func (t *ArtifactWriteTool) Name() string { return "artifact_write" }

// Description — описание для LLM.
func (t *ArtifactWriteTool) Description() string {
	return "Сохраняет (или перезаписывает) артефакт проекта. Параметры: type — тип " +
		"(epic, requirement, architecture, feature, story); title — заголовок; content — тело в Markdown; " +
		"id — идентификатор (необязательно, генерируется как {type}_{timestamp})."
}

// Parameters — JSON Schema аргументов.
func (t *ArtifactWriteTool) Parameters() agent.Schema {
	return agent.Schema{
		Type: "object",
		Properties: map[string]*agent.Property{
			"id":      {Type: "string", Description: "Идентификатор артефакта (необязательно; автогенерация)"},
			"type":    {Type: "string", Description: "Тип артефакта", Enum: []string{"epic", "requirement", "architecture", "feature", "story"}},
			"title":   {Type: "string", Description: "Заголовок артефакта"},
			"content": {Type: "string", Description: "Содержимое в Markdown"},
		},
		Required: []string{"type", "title", "content"},
	}
}

// Execute валидирует аргументы и сохраняет артефакт.
func (t *ArtifactWriteTool) Execute(ctx context.Context, args map[string]any) (*agent.ToolResult, error) {
	typeStr, err := argString(args, "type")
	if err != nil {
		return nil, err
	}
	title, err := argString(args, "title")
	if err != nil {
		return nil, err
	}
	content, err := argString(args, "content")
	if err != nil {
		return nil, err
	}
	if t.Store == nil {
		return nil, fmt.Errorf("tools: artifact_write: ArtifactStoreAPI не задан")
	}

	// Валидация типа через domain.ParseArtifactType.
	atype, perr := domain.ParseArtifactType(typeStr)
	if perr != nil {
		return &agent.ToolResult{
			Output: fmt.Sprintf("artifact_write: неизвестный тип %q (допустимы: epic, requirement, "+
				"architecture, feature, story)", typeStr),
			IsError: true,
		}, nil
	}
	if strings.TrimSpace(title) == "" {
		return &agent.ToolResult{
			Output:  "artifact_write: пустой заголовок артефакта",
			IsError: true,
		}, nil
	}

	// ID: явный (с проверкой на path traversal) или автогенерация {type}_{timestamp}.
	id := ""
	if s, e := argString(args, "id"); e == nil {
		id = strings.TrimSpace(s)
	}
	if id == "" {
		id = fmt.Sprintf("%s_%d", atype, time.Now().Unix())
	} else if verr := validateArtifactID(id); verr != nil {
		return &agent.ToolResult{Output: fmt.Sprintf("artifact_write: %v", verr), IsError: true}, nil
	}

	artifact := &domain.Artifact{
		ID:      id,
		Type:    atype,
		Title:   strings.TrimSpace(title),
		Status:  domain.Draft,
		Content: content,
	}
	if err := t.Store.Save(artifact); err != nil {
		return &agent.ToolResult{
			Output:  fmt.Sprintf("artifact_write: сохранение %q: %v", id, err),
			IsError: true,
		}, nil
	}

	stage, _ := domain.StageForType(atype)
	return &agent.ToolResult{
		Output: fmt.Sprintf("Артефакт %q сохранён (тип %s, этап %s, статус draft)", id, atype, stage),
		Metadata: map[string]any{
			"id":    id,
			"type":  string(atype),
			"stage": string(stage),
		},
	}, nil
}
