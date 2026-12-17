package app

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// DefaultMaxTokens — лимит токенов контекста по умолчанию.
const DefaultMaxTokens = 8000

// Приоритеты секций контекста при обрезке (больше — важнее).
// По спецификации: Story > Architecture > Requirements; исходный код —
// самый первый кандидат на удаление.
const (
	priorityStory        = 30
	priorityArchitecture = 20
	priorityRequirements = 10
	prioritySource       = 5
)

// contextSource — необходимый ContextBuilder набор методов хранилища.
type contextSource interface {
	ListByStage(stage domain.Stage) ([]*domain.Artifact, error)
	Load(id string) (*domain.Artifact, error)
}

// contextPart — секция контекста с приоритетом для обрезки.
type contextPart struct {
	title    string
	content  string
	priority int
}

// ContextBuilder собирает промпт (сообщения LLM) из артефактов проекта
// с учётом лимита токенов.
type ContextBuilder struct {
	store     contextSource
	maxTokens int      // суммарный лимит токенов контекста
	sourceDir string   // директория с исходным кодом (опционально)
}

// NewContextBuilder создаёт сборщик контекста с дефолтным лимитом токенов.
func NewContextBuilder(store contextSource) *ContextBuilder {
	return &ContextBuilder{
		store:     store,
		maxTokens: DefaultMaxTokens,
	}
}

// SetMaxTokens задаёт лимит токенов контекста.
func (b *ContextBuilder) SetMaxTokens(n int) {
	if n > 0 {
		b.maxTokens = n
	}
}

// SetSourceDir задаёт директорию с исходным кодом для контекста историй.
func (b *ContextBuilder) SetSourceDir(dir string) {
	b.sourceDir = dir
}

// BuildForStage собирает контекст для этапа: системный промпт +
// все артефакты этапа.
func (b *ContextBuilder) BuildForStage(stage domain.Stage) ([]llm.Message, error) {
	artifacts, err := b.store.ListByStage(stage)
	if err != nil {
		return nil, fmt.Errorf("app: чтение артефактов этапа %q: %w", stage, err)
	}

	parts := make([]contextPart, 0, len(artifacts))
	for _, a := range artifacts {
		parts = append(parts, contextPart{
			title:    a.Title,
			content:  a.Content,
			priority: priorityRequirements,
		})
	}

	system := fmt.Sprintf(
		"Ты — помощник по этапу жизненного цикла «%s». Ниже артефакты этого этапа.",
		stage,
	)
	return assembleMessages(system, parts, b.maxTokens), nil
}

// BuildForStory собирает контекст для реализации истории:
// Story + Architecture + Requirements + исходный код (если задан).
// При нехватке токенов секции обрезаются по приоритету:
// Story > Architecture > Requirements > Source.
func (b *ContextBuilder) BuildForStory(storyID string) ([]llm.Message, error) {
	story, err := b.store.Load(storyID)
	if err != nil {
		return nil, fmt.Errorf("app: загрузка истории %q: %w", storyID, err)
	}
	if story.Type != domain.Story {
		return nil, fmt.Errorf("app: артефакт %q не является историей (тип %q)", storyID, story.Type)
	}

	parts := []contextPart{
		{title: "История: " + story.Title, content: story.Content, priority: priorityStory},
	}

	// Архитектура (опциональная секция).
	if archs, err := b.store.ListByStage(domain.StageArchitecture); err == nil && len(archs) > 0 {
		parts = append(parts, contextPart{
			title:    "Архитектура",
			content:  joinArtifactContents(archs),
			priority: priorityArchitecture,
		})
	}

	// Требования (опциональная секция).
	if reqs, err := b.store.ListByStage(domain.StageRequirements); err == nil && len(reqs) > 0 {
		parts = append(parts, contextPart{
			title:    "Требования",
			content:  joinArtifactContents(reqs),
			priority: priorityRequirements,
		})
	}

	// Исходный код (если директория задана).
	if code := b.readSourceFiles(); code != "" {
		parts = append(parts, contextPart{
			title:    "Исходный код",
			content:  code,
			priority: prioritySource,
		})
	}

	system := "Ты — разработчик. Реализуй историю с учётом требований и архитектуры проекта."
	return assembleMessages(system, parts, b.maxTokens), nil
}

// assembleMessages собирает сообщения LLM из системного промпта и секций,
// предварительно обрезав секции под лимит токенов.
func assembleMessages(system string, parts []contextPart, maxTokens int) []llm.Message {
	// Бюджет считаем за вычетом системного промпта.
	parts = truncateParts(parts, maxTokens-estimateTokens(system))

	messages := make([]llm.Message, 0, len(parts)+1)
	messages = append(messages, llm.Message{Role: "system", Content: system})

	for _, p := range parts {
		if strings.TrimSpace(p.content) == "" {
			continue // пустые секции пропускаем
		}
		messages = append(messages, llm.Message{
			Role:    "user",
			Content: fmt.Sprintf("### %s\n\n%s", p.title, p.content),
		})
	}
	return messages
}

// truncateParts обрезает секции с наименьшим приоритетом (удваивая)
// до тех пор, пока суммарная оценка токенов не станет ≤ maxTokens.
func truncateParts(parts []contextPart, maxTokens int) []llm.Message {
	return nil // заглушка — реализация ниже
}
