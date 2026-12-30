// Тесты двухэтапной генерации: GenerateAndStage пишет файлы в
// staging-зону (.workplace/staging) без коммита, CommitPending применяет
// утверждённые файлы и коммитит. Фейки: mockCodeLLM и newStoryStore
// (code_generator_test.go) + stagingGit ниже.
package app

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// stagingGit — git-коммитер, записывающий коммиты (опционально — сбоем).
type stagingGit struct {
	mu      sync.Mutex
	commits []string
	files   [][]string
	err     error
}

func (g *stagingGit) Commit(message string, files []string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.err != nil {
		return g.err
	}
	g.commits = append(g.commits, message)
	g.files = append(g.files, append([]string(nil), files...))
	return nil
}

const stagingResponse = "```go\n// filename: main.go\npackage main\n\nfunc main() { println(\"staged\") }\n```\n"

func newStagingGen(t *testing.T, response string) (*CodeGenerator, *stagingGit, *mockCodeLLM, string) {
	t.Helper()
	llmC := &mockCodeLLM{response: response}
	g := &stagingGit{}
	store := newStoryStore()
	// story_002 нужен для TestGenerateAndStage_ReplacesPreviousSet
	store.artifacts[domain.StageStories] = append(store.artifacts[domain.StageStories], &domain.Artifact{
		ID: "story_002", Type: domain.ArtifactStory, Title: "Вторая история",
		Content: "# Вторая история", Status: domain.Draft,
	})
	gen := NewCodeGenerator(llmC, store, g, ProjectConfig{SkipValidation: true})
	out := t.TempDir()
	gen.SetOutputDir(out)
	return gen, g, llmC, out
}

// stagedOf — путь файла внутри staging-зоны (rel == "" — сама директория).
func stagedOf(out, rel string) string {
	return filepath.Join(out, ".workplace", "staging", filepath.FromSlash(rel))
}

// --- Этап 1: GenerateAndStage ------------------------------------------

func TestGenerateAndStage_WritesStagingNoCommit(t *testing.T) {
	gen, g, _, out := newStagingGen(t, stagingResponse)

	files, err := gen.GenerateAndStage("story_001")
	require.NoError(t, err)
	require.Len(t, files, 1)
	assert.Equal(t, "main.go", files[0].Path)
	assert.Contains(t, files[0].Content, "package main")
	assert.NotContains(t, files[0].Content, "// filename:")

	// Файл в staging-зоне, а не в корне проекта; коммита ещё нет.
	assert.FileExists(t, stagedOf(out, "main.go"))
	assert.NoFileExists(t, filepath.Join(out, "main.go"))
	assert.Empty(t, g.commits)

	// Pending-набор записан.
	p := gen.Pending()
	require.NotNil(t, p)
	assert.Equal(t, "story_001", p.StoryID)
	assert.Equal(t, []string{"main.go"}, p.Files)
	assert.False(t, p.CreatedAt.IsZero())

	// Pending() — копия: мутация наружу набор не ломает.
	p.Files[0] = "podmena.go"
	assert.Equal(t, []string{"main.go"}, gen.Pending().Files)
}

func TestGenerateAndStage_Subdirectory(t *testing.T) {
	response := "```go\n// filename: pkg/util/helper.go\npackage util\n```\n"
	gen, g, _, out := newStagingGen(t, response)

	files, err := gen.GenerateAndStage("story_001")
	require.NoError(t, err)
	require.Len(t, files, 1)
	assert.Equal(t, "pkg/util/helper.go", files[0].Path)
	assert.FileExists(t, stagedOf(out, "pkg/util/helper.go"))

	rels, err := gen.CommitPending()
	require.NoError(t, err)
	assert.Equal(t, []string{"pkg/util/helper.go"}, rels)
	assert.FileExists(t, filepath.Join(out, "pkg", "util", "helper.go"))
	require.Len(t, g.files, 1)
	assert.Equal(t, []string{"pkg/util/helper.go"}, g.files[0])
}

func TestGenerateAndStage_ReplacesPreviousSet(t *testing.T) {
	gen, _, llmC, out := newStagingGen(t, stagingResponse)

	_, err := gen.GenerateAndStage("story_001")
	require.NoError(t, err)

	// Вторая генерация замещает первую: старый файл удалён из staging.
	llmC.response = "```go\n// filename: other.go\npackage other\n```\n"
	files, err := gen.GenerateAndStage("story_002")
	require.NoError(t, err)
	require.Len(t, files, 1)
	assert.Equal(t, "other.go", files[0].Path)
	assert.NoFileExists(t, stagedOf(out, "main.go"))
	assert.FileExists(t, stagedOf(out, "other.go"))

	p := gen.Pending()
	require.NotNil(t, p)
	assert.Equal(t, "story_002", p.StoryID)
}

func TestGenerateAndStage_CustomStagingDir(t *testing.T) {
	gen, _, _, _ := newStagingGen(t, stagingResponse)
	custom := filepath.Join(t.TempDir(), "custom-staging")
	gen.SetStagingDir(custom)

	files, err := gen.GenerateAndStage("story_001")
	require.NoError(t, err)
	require.Len(t, files, 1)
	assert.FileExists(t, filepath.Join(custom, "main.go"))

	rels, err := gen.CommitPending()
	require.NoError(t, err)
	assert.Equal(t, []string{"main.go"}, rels)
}

// --- Правки пользователя --------------------------------------------------

func TestUpdateStagedFile_Errors(t *testing.T) {
	gen, _, _, out := newStagingGen(t, stagingResponse)

	// Pending-набора нет.
	assert.ErrorIs(t, gen.UpdateStagedFile("main.go", "x"), ErrNoPending)

	_, err := gen.GenerateAndStage("story_001")
	require.NoError(t, err)

	// Неизвестный файл.
	assert.ErrorIs(t, gen.UpdateStagedFile("nope.go", "x"), ErrStagedFileNotFound)

	// Path traversal: лексика, абсолютный путь и выход через «..».
	assert.ErrorIs(t, gen.UpdateStagedFile("../evil.go", "x"), ErrPathTraversal)
	assert.ErrorIs(t, gen.UpdateStagedFile("../../evil.go", "x"), ErrPathTraversal)
	assert.ErrorIs(t, gen.UpdateStagedFile(filepath.Join(out, "abs.go"), "x"), ErrPathTraversal)
	assert.NoFileExists(t, filepath.Join(out, ".workplace", "evil.go"))

	// Пустое содержимое допустимо.
	require.NoError(t, gen.UpdateStagedFile("main.go", ""))
	data, err := os.ReadFile(stagedOf(out, "main.go"))
	require.NoError(t, err)
	assert.Equal(t, "", string(data))
}

// --- Этап 2: CommitPending / DiscardPending -------------------------------

func TestCommitPending_AppliesEditsAndCommits(t *testing.T) {
	gen, g, _, out := newStagingGen(t, stagingResponse)

	_, err := gen.GenerateAndStage("story_001")
	require.NoError(t, err)

	// Пользователь отредактировал файл в панели Review.
	edited := "package main // edited\n\nfunc main() {}\n"
	require.NoError(t, gen.UpdateStagedFile("main.go", edited))

	rels, err := gen.CommitPending()
	require.NoError(t, err)
	assert.Equal(t, []string{"main.go"}, rels)

	// Правка доехала до проекта.
	data, err := os.ReadFile(filepath.Join(out, "main.go"))
	require.NoError(t, err)
	assert.Equal(t, edited, string(data))

	// Коммит корректный: сообщение и пути.
	require.Len(t, g.commits, 1)
	assert.Equal(t, "feat(story_001): generated code", g.commits[0])
	assert.Equal(t, []string{"main.go"}, g.files[0])

	// Staging очищен, pending пуст.
	assert.Nil(t, gen.Pending())
	assert.NoDirExists(t, stagedOf(out, ""))

	// Повторный коммит — ErrNoPending.
	_, err = gen.CommitPending()
	assert.ErrorIs(t, err, ErrNoPending)
}

func TestCommitPending_GitErrorKeepsPending(t *testing.T) {
	gen, g, _, out := newStagingGen(t, stagingResponse)

	_, err := gen.GenerateAndStage("story_001")
	require.NoError(t, err)

	boom := errors.New("boom")
	g.mu.Lock()
	g.err = boom
	g.mu.Unlock()

	_, err = gen.CommitPending()
	require.Error(t, err)
	assert.ErrorIs(t, err, boom)
	assert.Contains(t, err.Error(), "git commit")

	// Набор выжил — повтор после починки git проходит.
	g.mu.Lock()
	g.err = nil
	g.mu.Unlock()
	rels, err := gen.CommitPending()
	require.NoError(t, err)
	assert.Equal(t, []string{"main.go"}, rels)
	assert.FileExists(t, filepath.Join(out, "main.go"))
}

func TestDiscardPending(t *testing.T) {
	gen, g, _, out := newStagingGen(t, stagingResponse)

	_, err := gen.GenerateAndStage("story_001")
	require.NoError(t, err)

	require.NoError(t, gen.DiscardPending())
	assert.Nil(t, gen.Pending())
	assert.NoDirExists(t, stagedOf(out, ""))
	assert.Empty(t, g.commits)
	assert.NoFileExists(t, filepath.Join(out, "main.go"))

	assert.ErrorIs(t, gen.DiscardPending(), ErrNoPending)
}

// --- Один этап не сломан ---------------------------------------------------

func TestGenerateCode_StillCommitsImmediately(t *testing.T) {
	gen, g, _, out := newStagingGen(t, stagingResponse)

	require.NoError(t, gen.GenerateCode("story_001"))

	// Классический путь: файл сразу в проекте, коммит сделан, staging не создан.
	assert.FileExists(t, filepath.Join(out, "main.go"))
	require.Len(t, g.commits, 1)
	assert.Equal(t, "feat(story_001): generated code", g.commits[0])
	assert.Equal(t, []string{"main.go"}, g.files[0])
	assert.NoDirExists(t, stagedOf(out, ""))
	assert.Nil(t, gen.Pending())
}
