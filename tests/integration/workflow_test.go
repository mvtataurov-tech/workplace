//go:build integration

package integration

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/app"
	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
	"github.com/mvtataurov-tech/workplace/internal/testutil"
)

// helloCode — ответ «LLM»: маленький, но настоящий Go-модуль с тестом.
const helloCode = "Вот реализация.\n\n" +
	"```\n// filename: go.mod\nmodule example.com/hello\n\ngo 1.21\n```\n\n" +
	"```go\n// filename: hello.go\npackage hello\n\n// Greet возвращает приветствие.\nfunc Greet(name string) string { return \"Hello, \" + name }\n```\n\n" +
	"```go\n// filename: hello_test.go\npackage hello\n\nimport \"testing\"\n\nfunc TestGreet(t *testing.T) {\n\tif Greet(\"Go\") != \"Hello, Go\" {\n\t\tt.Fatal(\"unexpected greeting\")\n\t}\n}\n```\n"

// saveStageArtifacts создаёт по одному артефакту нужного типа.
func saveArtifacts(t *testing.T, p *project) {
	t.Helper()
	items := []*domain.Artifact{
		testutil.NewArtifact(testutil.WithID("epic_001"), testutil.WithType(domain.Epic),
			testutil.WithTitle("Приветствия"), testutil.WithContent("Сервис приветствий пользователей.")),
		testutil.NewArtifact(testutil.WithID("req_001"), testutil.WithType(domain.Requirement),
			testutil.WithTitle("Формат приветствия"), testutil.WithContent("Приветствие начинается со слова Hello.")),
		testutil.NewArtifact(testutil.WithID("arch_001"), testutil.WithType(domain.Architecture),
			testutil.WithTitle("Пакет hello"), testutil.WithContent("Один пакет hello без зависимостей.")),
		testutil.NewArtifact(testutil.WithID("story_001"), testutil.WithType(domain.ArtifactStory),
			testutil.WithTitle("Функция Greet"), testutil.WithContent("Как пользователь, я хочу вызвать Greet(name).")),
	}
	for _, a := range items {
		require.NoError(t, p.Store.Save(a))
	}
}

// Полный путь: этапы утверждаются с настоящими git-коммитами, затем код
// генерируется через настоящий LLM-клиент (HTTP-фейк), коммитится и
// собирается/тестируется настоящим shell-раннером.
func TestFullWorkflowRealGitRealLLM(t *testing.T) {
	requireTool(t, "go")
	p := newProject(t)
	saveArtifacts(t, p)

	srv := newLLMServer(t, always(reply{Content: helloCode}))
	client := newClient(t, srv, nil, llm.NewCache(t.TempDir()))

	// 1. Утверждение этапов: Epic → Requirements → Architecture → Features → Stories.
	for _, stage := range []domain.Stage{
		domain.StageEpic, domain.StageRequirements, domain.StageArchitecture,
		domain.StageFeatures, // этап без артефактов: коммитить нечего, но утвердить можно
		domain.StageStories,
	} {
		require.NoError(t, p.Stages.Transition(stage, domain.Approved), "этап %s", stage)
	}
	assert.Equal(t, domain.StageImplementation, p.Stages.GetCurrentStage())
	assert.Equal(t, []string{
		"chore: init", "Approve epic", "Approve requirements", "Approve architecture", "Approve stories",
	}, commitSubjects(t, p.Dir), "пустой этап features не создаёт коммит")

	// Артефакты на диске получили статус approved.
	for _, id := range []string{"epic_001", "req_001", "arch_001", "story_001"} {
		a, err := p.Store.Load(id)
		require.NoError(t, err)
		assert.Equal(t, domain.Approved, a.Status, id)
	}

	// 2. Генерация кода из контекста артефактов.
	gen := app.NewCodeGenerator(client, p.Store, p.Git, app.ProjectConfig{SkipValidation: true})
	gen.SetOutputDir(p.Dir)
	gen.SetSourceDir(p.Dir)
	require.NoError(t, gen.GenerateCode("story_001"))

	require.Equal(t, 1, srv.Calls())
	prompt := srv.Requests()[0].text()
	assert.Contains(t, prompt, "Функция Greet", "в запросе — история")
	assert.Contains(t, prompt, "начинается со слова Hello", "в запросе — требование из хранилища")
	assert.Contains(t, prompt, "Один пакет hello", "в запросе — архитектура из хранилища")
	assert.Equal(t, "primary-model", srv.Requests()[0].Model)

	assert.Equal(t, "feat(story_001): generated code", commitSubjects(t, p.Dir)[5])
	assert.ElementsMatch(t, []string{
		"README.md", "go.mod", "hello.go", "hello_test.go",
		".workplace/epic_001.md", ".workplace/req_001.md", ".workplace/arch_001.md", ".workplace/story_001.md",
	}, trackedFiles(t, p.Dir))
	assert.Empty(t, gitOut(t, p.Dir, "status", "--porcelain"), "рабочее дерево чистое")

	// 3. Сборка и тесты сгенерированного кода настоящим shell-раннером.
	sh := newShell()
	res, err := sh.Run(context.Background(), "go build ./... && go test ./...", p.Dir)
	require.NoError(t, err, "stdout=%v", res)
	assert.Contains(t, res.Stdout, "ok")
}

// Повторная генерация с тем же ответом (из кэша LLM) не падает на «нечего
// коммитить» и не обращается к серверу второй раз.
func TestRegenerationFromCacheIsIdempotent(t *testing.T) {
	p := newProject(t)
	saveArtifacts(t, p)
	srv := newLLMServer(t, always(reply{Content: helloCode}))
	cache := llm.NewCache(t.TempDir())
	client := newClient(t, srv, nil, cache)

	gen := app.NewCodeGenerator(client, p.Store, p.Git, app.ProjectConfig{SkipValidation: true})
	gen.SetOutputDir(p.Dir)
	require.NoError(t, gen.GenerateCode("story_001"))
	before := len(commitSubjects(t, p.Dir))

	require.NoError(t, gen.GenerateCode("story_001"))
	assert.Equal(t, 1, srv.Calls(), "второй ответ взят из кэша")
	assert.Equal(t, before, len(commitSubjects(t, p.Dir)), "новых коммитов нет")
}

// Изменение артефакта инвалидирует кэш: ArtifactCacheSync + кэш + генератор.
func TestArtifactChangeInvalidatesLLMCache(t *testing.T) {
	p := newProject(t)
	saveArtifacts(t, p)
	srv := newLLMServer(t, func(n int, _ chatRequest) reply {
		if n == 0 {
			return reply{Content: helloCode}
		}
		return reply{Content: strings.ReplaceAll(helloCode, "Hello, ", "Hi, ")}
	})
	cache := llm.NewCache(t.TempDir())
	client := newClient(t, srv, nil, cache)

	gen := app.NewCodeGenerator(client, p.Store, p.Git, app.ProjectConfig{SkipValidation: true})
	gen.SetOutputDir(p.Dir)
	gen.SetCacheSync(app.NewArtifactCacheSync(p.Store, cache))

	require.NoError(t, gen.GenerateCode("story_001"))
	require.NoError(t, gen.GenerateCode("story_001"))
	assert.Equal(t, 1, srv.Calls(), "без изменений — из кэша")

	req, err := p.Store.Load("req_001")
	require.NoError(t, err)
	req.Content = "Приветствие начинается со слова Hi."
	require.NoError(t, p.Store.Save(req))

	require.NoError(t, gen.GenerateCode("story_001"))
	assert.Equal(t, 2, srv.Calls(), "после правки требования кэш сброшен")
	data, err := os.ReadFile(filepath.Join(p.Dir, "hello.go"))
	require.NoError(t, err)
	assert.Contains(t, string(data), "Hi, ")
	assert.Equal(t, "feat(story_001): generated code", commitSubjects(t, p.Dir)[len(commitSubjects(t, p.Dir))-1])
}

// Ошибка LLM (5xx после всех повторов) не оставляет ни файлов, ни коммитов.
func TestLLMFailureLeavesRepositoryUntouched(t *testing.T) {
	p := newProject(t)
	saveArtifacts(t, p)
	srv := newLLMServer(t, always(reply{Status: 500}))
	client := newClient(t, srv, nil)

	gen := app.NewCodeGenerator(client, p.Store, p.Git, app.ProjectConfig{SkipValidation: true})
	gen.SetOutputDir(p.Dir)
	err := gen.GenerateCode("story_001")
	require.Error(t, err)
	assert.Equal(t, 3, srv.Calls(), "все попытки исчерпаны")
	assert.Equal(t, []string{"chore: init"}, commitSubjects(t, p.Dir))
	assert.NoFileExists(t, filepath.Join(p.Dir, "hello.go"))
}

// Вторая история видит код первой: ContextBuilder читает реальные файлы проекта.
func TestSecondStoryContextContainsGeneratedCode(t *testing.T) {
	p := newProject(t)
	saveArtifacts(t, p)
	require.NoError(t, p.Store.Save(testutil.NewArtifact(testutil.WithID("story_002"),
		testutil.WithType(domain.ArtifactStory), testutil.WithTitle("Прощание"),
		testutil.WithContent("Добавить функцию Bye."))))
	srv := newLLMServer(t, func(n int, _ chatRequest) reply {
		if n == 0 {
			return reply{Content: helloCode}
		}
		return reply{Content: "```go\n// filename: bye.go\npackage hello\n\nfunc Bye() string { return \"bye\" }\n```"}
	})
	client := newClient(t, srv, nil)

	gen := app.NewCodeGenerator(client, p.Store, p.Git, app.ProjectConfig{SkipValidation: true})
	gen.SetOutputDir(p.Dir)
	gen.SetSourceDir(p.Dir)
	require.NoError(t, gen.GenerateCode("story_001"))
	require.NoError(t, gen.GenerateCode("story_002"))

	second := srv.Requests()[1].text()
	assert.Contains(t, second, "func Greet", "код первой истории попал в контекст второй")
	assert.Contains(t, second, "Добавить функцию Bye")
	subjects := commitSubjects(t, p.Dir)
	assert.Equal(t, "feat(story_002): generated code", subjects[len(subjects)-1])
	assert.FileExists(t, filepath.Join(p.Dir, "bye.go"))
}

// Сбой git при утверждении этапа откатывает статус; после устранения причины
// повтор проходит.
func TestStageApprovalRollsBackOnGitFailure(t *testing.T) {
	p := newProject(t)
	saveArtifacts(t, p)

	lock := filepath.Join(p.Dir, ".git", "index.lock")
	require.NoError(t, os.WriteFile(lock, nil, 0o644))

	err := p.Stages.Transition(domain.StageEpic, domain.Approved)
	require.Error(t, err)
	assert.Equal(t, domain.StageEpic, p.Stages.GetCurrentStage(), "этап не сдвинулся")
	assert.NotEqual(t, domain.Approved, p.Stages.GetStageStatus(domain.StageEpic), "статус откатан")
	assert.Equal(t, []string{"chore: init"}, commitSubjects(t, p.Dir))

	require.NoError(t, os.Remove(lock))
	require.NoError(t, p.Stages.Transition(domain.StageEpic, domain.Approved))
	assert.Equal(t, domain.StageRequirements, p.Stages.GetCurrentStage())
	assert.Equal(t, "Approve epic", commitSubjects(t, p.Dir)[1])
}

// Этап без артефактов и повторное утверждение уже зафиксированных файлов —
// не ошибка (git сообщает «нечего коммитить»).
func TestApproveWithNothingToCommit(t *testing.T) {
	p := newProject(t)
	require.NoError(t, p.Stages.Transition(domain.StageEpic, domain.Approved), "эпик без артефактов")
	assert.Equal(t, domain.StageRequirements, p.Stages.GetCurrentStage())
	assert.Equal(t, []string{"chore: init"}, commitSubjects(t, p.Dir))
}
