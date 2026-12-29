package app

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// Load — мок-реализация для интерфейса contextSource. Метод добавляется
// к mockStore из stage_manager_test.go (тот же пакет).
func (m *mockStore) Load(id string) (*domain.Artifact, error) {
	for _, list := range m.artifacts {
		for _, a := range list {
			if a.ID == id {
				return a, nil
			}
		}
	}
	return nil, fmt.Errorf("storage: артефакт %q не найден", id)
}

// newStoryStore — хранилище с историей, требованиями и архитектурой.
func newStoryStore() *mockStore {
	return &mockStore{
		artifacts: map[domain.Stage][]*domain.Artifact{
			domain.StageStories: {
				{ID: "story_001", Type: domain.ArtifactStory, Title: "Вход по логину",
					Content: "# История\nКак пользователь, я хочу входить по логину и паролю.",
					Status:  domain.Draft},
			},
			domain.StageRequirements: {
				{ID: "req_001", Type: domain.Requirement, Title: "Авторизация",
					Content: "# Требование\nСистема должна поддерживать авторизацию.",
					Status:  domain.Approved},
			},
			domain.StageArchitecture: {
				{ID: "arch_001", Type: domain.Architecture, Title: "Схема auth",
					Content: "# Архитектура\nМодуль auth + хранилище сессий.",
					Status:  domain.Approved},
			},
		},
	}
}

// joinMessageContents — склейка всех сообщений для проверок подстрок.
func joinMessageContents(messages []llm.Message) string {
	var sb strings.Builder
	for _, m := range messages {
		sb.WriteString(m.Content)
		sb.WriteString("\n")
	}
	return sb.String()
}

// =====================================================================
// Тесты BuildForStory.
// =====================================================================

func TestContextBuilderForStory(t *testing.T) {
	builder := NewContextBuilder(newStoryStore())

	messages, err := builder.BuildForStory("story_001")
	require.NoError(t, err)
	assert.NotEmpty(t, messages)

	// Первое сообщение — системный промпт.
	assert.Equal(t, "system", messages[0].Role)

	// В контексте есть история, требования и архитектура.
	all := joinMessageContents(messages)
	assert.Contains(t, all, "входить по логину и паролю")
	assert.Contains(t, all, "Требования")
	assert.Contains(t, all, "Архитектура")
}

func TestContextBuilderStoryNotFound(t *testing.T) {
	builder := NewContextBuilder(newStoryStore())

	_, err := builder.BuildForStory("missing")
	assert.Error(t, err)
}

func TestContextBuilderNotAStory(t *testing.T) {
	builder := NewContextBuilder(newStoryStore())

	// req_001 — требование, а не история.
	_, err := builder.BuildForStory("req_001")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "не является историей")
}

// =====================================================================
// Тесты BuildForStage.
// =====================================================================

func TestContextBuilderForStage(t *testing.T) {
	builder := NewContextBuilder(newStoryStore())

	messages, err := builder.BuildForStage(domain.StageRequirements)
	require.NoError(t, err)
	require.NotEmpty(t, messages)

	assert.Equal(t, "system", messages[0].Role)
	assert.Contains(t, messages[0].Content, "requirements")
	assert.Contains(t, joinMessageContents(messages), "Система должна поддерживать авторизацию")
}

// =====================================================================
// Тесты лимита токенов.
// =====================================================================

func TestContextBuilderTokenLimit(t *testing.T) {
	store := &mockStore{
		artifacts: map[domain.Stage][]*domain.Artifact{
			domain.StageStories: {
				{ID: "story_001", Type: domain.ArtifactStory, Title: "Вход",
					Content: "Реализовать вход по логину и паролю.", Status: domain.Draft},
			},
			domain.StageRequirements: {
				{ID: "req_001", Type: domain.Requirement, Title: "Большие требования",
					Content: strings.Repeat("R", 3000), Status: domain.Draft},
			},
			domain.StageArchitecture: {
				{ID: "arch_001", Type: domain.Architecture, Title: "Большая архитектура",
					Content: strings.Repeat("A", 3000), Status: domain.Draft},
			},
		},
	}

	builder := NewContextBuilder(store)
	// Жёсткий лимит (истории, guard-инструкции и обёртка <project_files>
	// остаётся мало места): бюджет пересчитан под контейнеры данных.
	builder.SetMaxTokens(500)

	messages, err := builder.BuildForStory("story_001")
	require.NoError(t, err)

	all := joinMessageContents(messages)

	// История (наивысший приоритет) сохранена полностью.
	assert.Contains(t, all, "Реализовать вход по логину и паролю.")

	// Гигантские секции обрезаны — целых 100-символьных кусков нет.
	assert.NotContains(t, all, strings.Repeat("R", 100))
	assert.NotContains(t, all, strings.Repeat("A", 100))
}

// =====================================================================
// Тесты исходного кода в контексте.
// =====================================================================

func TestContextBuilderSourceFiles(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o644))

	builder := NewContextBuilder(newStoryStore())
	builder.SetSourceDir(dir)

	messages, err := builder.BuildForStory("story_001")
	require.NoError(t, err)

	all := joinMessageContents(messages)
	assert.Contains(t, all, "package main")
	assert.Contains(t, all, "Исходный код")
}
