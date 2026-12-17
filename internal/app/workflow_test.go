package app

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/shell"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/storage"
)

// TestFullWorkflow — сквозной интеграционный тест полного цикла проекта:
//
//	1–2.  Epic → утверждение (коммит «Approve epic»)
//	3–4.  Requirements → утверждение
//	5–6.  Architecture → утверждение
//	7.    Features (проходной) + Story в хранилище
//	8.    Генерация кода по истории (mock LLM → файлы → коммит)
//	9.    Сборка через Shell Runner (реальный sh)
//	10.   Генерация CI workflow (.github/workflows/ci.yml + коммит)
//
// Используются реальные FileStore и Shell Runner; git и LLM — моки
// (mockGit, mockCodeLLM из stage_manager_test.go / code_generator_test.go).
func TestFullWorkflow(t *testing.T) {
	dir := t.TempDir()
	store := storage.NewFileStore(filepath.Join(dir, ".workplace"))
	g := &mockGit{}
	manager := NewStageManager(store, g)

	saveArtifact := func(a *domain.Artifact) {
		require.NoError(t, a.Validate())
		require.NoError(t, store.Save(a))
	}

	// --- 1–2. Epic: создание и утверждение ---
	saveArtifact(&domain.Artifact{
		ID: "epic_001", Type: domain.Epic, Title: "Эпик: workplace",
		Status: domain.Draft, Content: "# Эпик\n\nРабочее место разработчика.",
	})
	require.NoError(t, manager.Transition(domain.StageEpic, domain.Approved))
	assert.Equal(t, domain.StageRequirements, manager.GetCurrentStage())

	// --- 3–4. Requirements: создание и утверждение ---
	saveArtifact(&domain.Artifact{
		ID: "req_001", Type: domain.Requirement, Title: "TUI с чатом",
		Status: domain.Draft, Content: "# Требование\n\nЧат-панель с LLM.",
	})
	require.NoError(t, manager.Transition(domain.StageRequirements, domain.Approved))
	assert.Equal(t, domain.StageArchitecture, manager.GetCurrentStage())

	// --- 5–6. Architecture: создание и утверждение ---
	saveArtifact(&domain.Artifact{
		ID: "arch_001", Type: domain.Architecture, Title: "Слои clean architecture",
		Status: domain.Draft, Content: "# Архитектура\n\ndomain / app / infrastructure / ui.",
	})
	require.NoError(t, manager.Transition(domain.StageArchitecture, domain.Approved))

	// --- 7. Features (проходной этап) + Story ---
	// Этап нельзя пропустить: утверждаем пустые Features и доходим до Stories.
	require.NoError(t, manager.Transition(domain.StageFeatures, domain.Approved))
	assert.Equal(t, domain.StageStories, manager.GetCurrentStage())

	saveArtifact(&domain.Artifact{
		ID: "story_001", Type: domain.ArtifactStory, Title: "Как dev, хочу hello world",
		Status: domain.Draft, Content: "# Story\n\nПрограмма печатает hello.",
	})

	// Артефакты утверждённых этапов — approved в хранилище.
	epics, err := store.ListByStage(domain.StageEpic)
	require.NoError(t, err)
	require.Len(t, epics, 1)
	assert.Equal(t, domain.Approved, epics[0].Status)

	// --- 8. Генерация кода по истории (mock LLM) ---
	mock := &mockCodeLLM{response: codeResponse}
	generator := NewCodeGenerator(mock, store, g)
	generator.SetOutputDir(dir)
	require.NoError(t, generator.GenerateCode("story_001"))

	mainData, err := os.ReadFile(filepath.Join(dir, "main.go"))
	require.NoError(t, err)
	assert.Contains(t, string(mainData), "func main()")

	// --- 9. Сборка через Shell Runner (реальный sh) ---
	runner := shell.NewShellRunner()
	result, err := runner.Run(context.Background(), "echo built", dir)
	require.NoError(t, err)
	assert.Equal(t, "built\n", result.Stdout)

	// --- 10. Генерация CI workflow + коммит ---
	ciGenerator := NewCICDGenerator(g)
	ciGenerator.SetOutputDir(dir)
	path, err := ciGenerator.Generate(DefaultCIConfig(), true)
	require.NoError(t, err)
	assert.Equal(t, ".github/workflows/ci.yml", path)

	workflowData, err := os.ReadFile(filepath.Join(dir, ".github", "workflows", "ci.yml"))
	require.NoError(t, err)
	assert.Contains(t, string(workflowData), "actions/checkout@v4")
	assert.Contains(t, string(workflowData), "go test ./...")

	// --- Итоговый журнал git-коммитов: весь путь пройден ---
	for _, want := range []string{
		"Approve epic",
		"Approve requirements",
		"Approve architecture",
		"Approve features",
		"feat(story_001): generated code",
		"ci: add GitHub Actions workflow",
	} {
		assert.Contains(t, g.commits, want)
	}

	// Статусы этапов для сайдбара.
	statuses := manager.Statuses()
	assert.Equal(t, domain.Approved, statuses[0]) // Epic
	// Утверждены Epic…Features → текущий этап Stories (этапы нельзя пропустить).
	assert.Equal(t, domain.StageStories, manager.GetCurrentStage())
}
