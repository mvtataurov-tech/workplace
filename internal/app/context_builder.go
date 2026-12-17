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
	maxTokens int    // суммарный лимит токенов контекста
	sourceDir string // директория с исходным кодом (опционально)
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
	if story.Type != domain.ArtifactStory {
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

// truncMarker — пометка об усечении секции.
const truncMarker = "\n…(обрезано)"

// truncateParts обрезает секции с наименьшим приоритетом (удваивая длину)
// до тех пор, пока суммарная оценка токенов не станет ≤ maxTokens.
func truncateParts(parts []contextPart, maxTokens int) []contextPart {
	if maxTokens <= 0 {
		return parts
	}

	total := func() int {
		sum := 0
		for _, p := range parts {
			sum += estimateTokens(p.title) + estimateTokens(p.content)
		}
		return sum
	}

	for total() > maxTokens {
		// Ищем непустую секцию с наименьшим приоритетом.
		idx, minPriority := -1, 0
		for i := range parts {
			if strings.TrimSpace(parts[i].content) == "" {
				continue
			}
			if idx == -1 || parts[i].priority < minPriority {
				idx, minPriority = i, parts[i].priority
			}
		}
		if idx == -1 {
			break // все секции пустые — дальше обрезать нечего
		}

		// Пометку убираем перед повторным усечением, чтобы длина
		// секции строго убывала (иначе цикл становится бесконечным).
		runes := []rune(strings.TrimSuffix(parts[idx].content, truncMarker))
		if len(runes) <= 2*utf8.RuneCountInString(truncMarker) {
			parts[idx].content = "" // совсем маленькая — удаляем
			continue
		}
		// Усекаем секцию вдвое с пометкой.
		parts[idx].content = string(runes[:len(runes)/2]) + truncMarker
	}

	return parts
}

// estimateTokens — грубая оценка количества токенов: один руна ≈ один токен
// (консервативная эвристика без токенизатора).
func estimateTokens(s string) int {
	return utf8.RuneCountInString(s)
}

// joinArtifactContents склеивает содержимое нескольких артефактов
// с заголовками.
func joinArtifactContents(artifacts []*domain.Artifact) string {
	var b strings.Builder
	for _, a := range artifacts {
		fmt.Fprintf(&b, "## %s\n\n%s\n\n", a.Title, a.Content)
	}
	return b.String()
}

// readSourceFiles читает *.go файлы из sourceDir (плоский обзор,
// максимум 20 файлов). Пустая директория или ошибка — пустая строка.
func (b *ContextBuilder) readSourceFiles() string {
	if b.sourceDir == "" {
		return ""
	}

	matches, err := filepath.Glob(filepath.Join(b.sourceDir, "*.go"))
	if err != nil {
		return ""
	}

	var sb strings.Builder
	count := 0
	for _, path := range matches {
		if count >= 20 {
			break // ограничение на объём кода в контексте
		}
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		fmt.Fprintf(&sb, "// filename: %s\n%s\n\n", filepath.Base(path), string(data))
		count++
	}
	return sb.String()
}
