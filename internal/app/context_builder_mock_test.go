// Тесты ContextBuilder на моках testify и фикстурах internal/testdata:
// сборка контекста этапа, приоритеты обрезки, лимиты токенов, релевантность
// файлов кода, кэш токенов файлов и пользовательский токенизатор.
package app

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/app/mocks"
	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/storage"
	"github.com/mvtataurov-tech/workplace/internal/testutil"
)

// fixtureArtifact разбирает артефакт из internal/testdata/artifacts.
func fixtureArtifact(t *testing.T, name string) *domain.Artifact {
	t.Helper()
	a, err := storage.ParseArtifact([]byte(testutil.Fixture(t, "artifacts/"+name)))
	require.NoError(t, err, name)
	return a
}

// storyMocks настраивает мок хранилища: история + (опционально) требования
// и архитектура. nil означает «артефактов этапа нет».
func storyMocks(story *domain.Artifact, req, arch []*domain.Artifact) *mocks.MockArtifactStore {
	store := new(mocks.MockArtifactStore)
	store.On("Load", story.ID).Return(story, nil)
	store.On("ListByStage", domain.StageRequirements).Return(req, nil)
	store.On("ListByStage", domain.StageArchitecture).Return(arch, nil)
	return store
}

// -------------------------- BuildForStage ----------------------------

// TestContextBuilder_BuildForStage_AllStages — контекст собирается для
// каждого этапа: системный промпт называет этап, артефакты включены.
func TestContextBuilder_BuildForStage_AllStages(t *testing.T) {
	t.Parallel()
	for _, stage := range domain.AllStages {
		stage := stage
		t.Run(string(stage), func(t *testing.T) {
			t.Parallel()
			store := new(mocks.MockArtifactStore)
			store.On("ListByStage", stage).Return([]*domain.Artifact{
				testutil.NewArtifact(testutil.WithTitle("Артефакт A"), testutil.WithContent("тело A")),
				testutil.NewArtifact(testutil.WithTitle("Артефакт B"), testutil.WithContent("тело B")),
			}, nil)

			messages, err := NewContextBuilder(store).BuildForStage(stage)

			require.NoError(t, err)
			require.Len(t, messages, 3, "system + два артефакта")
			assert.Equal(t, "system", messages[0].Role)
			assert.Contains(t, messages[0].Content, string(stage))
			assert.Contains(t, messages[1].Content, "### Артефакт A")
			assert.Contains(t, messages[2].Content, "тело B")
			store.AssertExpectations(t)
		})
	}
}

// TestContextBuilder_BuildForStage_Edge — пустой этап, пустое тело,
// статус Draft (включается без предупреждения), ошибка хранилища.
func TestContextBuilder_BuildForStage_Edge(t *testing.T) {
	t.Parallel()

	t.Run("нет артефактов — только системный промпт", func(t *testing.T) {
		t.Parallel()
		store := new(mocks.MockArtifactStore)
		store.On("ListByStage", domain.StageEpic).Return(nil, nil)
		messages, err := NewContextBuilder(store).BuildForStage(domain.StageEpic)
		require.NoError(t, err)
		assert.Len(t, messages, 1)
	})

	t.Run("пустое тело пропускается", func(t *testing.T) {
		t.Parallel()
		store := new(mocks.MockArtifactStore)
		store.On("ListByStage", domain.StageEpic).Return([]*domain.Artifact{
			testutil.NewArtifact(testutil.WithContent("  \n")),
		}, nil)
		messages, err := NewContextBuilder(store).BuildForStage(domain.StageEpic)
		require.NoError(t, err)
		assert.Len(t, messages, 1)
	})

	t.Run("черновик включается в контекст", func(t *testing.T) {
		t.Parallel()
		store := new(mocks.MockArtifactStore)
		store.On("ListByStage", domain.StageEpic).Return([]*domain.Artifact{
			fixtureArtifact(t, "valid_epic.md"), // статус draft
		}, nil)
		messages, err := NewContextBuilder(store).BuildForStage(domain.StageEpic)
		require.NoError(t, err)
		assert.Contains(t, joinMessageContents(messages), "Система авторизации")
	})

	t.Run("ошибка хранилища оборачивается", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("диск недоступен")
		store := new(mocks.MockArtifactStore)
		store.On("ListByStage", domain.StageEpic).Return(nil, boom)
		_, err := NewContextBuilder(store).BuildForStage(domain.StageEpic)
		require.Error(t, err)
		assert.ErrorIs(t, err, boom)
		assert.Contains(t, err.Error(), "epic")
	})

	t.Run("лимит токенов обрезает большой артефакт", func(t *testing.T) {
		t.Parallel()
		store := new(mocks.MockArtifactStore)
		store.On("ListByStage", domain.StageEpic).Return([]*domain.Artifact{
			testutil.NewArtifact(testutil.WithContent(testutil.LargeContent(64))),
		}, nil)
		b := NewContextBuilder(store)
		b.SetMaxTokens(500)
		messages, err := b.BuildForStage(domain.StageEpic)
		require.NoError(t, err)
		total := 0
		for _, m := range messages {
			total += estimateTokens(m.Content)
		}
		assert.LessOrEqual(t, total, 500+estimateTokens("### Test Epic\n\n"))
		assert.Contains(t, joinMessageContents(messages), "обрезано")
	})
}

// -------------------------- truncateParts ----------------------------

// TestTruncateParts_Table — приоритеты и границы обрезки секций.
func TestTruncateParts_Table(t *testing.T) {
	t.Parallel()
	big := strings.Repeat("x", 4000)

	t.Run("в лимите ничего не меняется", func(t *testing.T) {
		t.Parallel()
		parts := []contextPart{{title: "a", content: "короткий", priority: 1}}
		out := truncateParts(parts, 1000)
		assert.Equal(t, "короткий", out[0].content)
	})

	t.Run("нулевой лимит отключает обрезку", func(t *testing.T) {
		t.Parallel()
		out := truncateParts([]contextPart{{title: "a", content: big, priority: 1}}, 0)
		assert.Equal(t, big, out[0].content)
	})

	t.Run("первой режется секция с низким приоритетом", func(t *testing.T) {
		t.Parallel()
		parts := []contextPart{
			{title: "story", content: strings.Repeat("s", 400), priority: priorityStory},
			{title: "arch", content: strings.Repeat("a", 400), priority: priorityArchitecture},
			{title: "req", content: strings.Repeat("r", 400), priority: priorityRequirements},
		}
		out := truncateParts(parts, 900)
		assert.Equal(t, 400, len(out[0].content), "story не тронута")
		assert.Equal(t, 400, len(out[1].content), "architecture не тронута")
		assert.Less(t, len(out[2].content), 400, "requirements обрезаны")
		assert.True(t, strings.HasSuffix(out[2].content, truncMarker))
	})

	t.Run("секция сжимается до нуля, когда всё не помещается", func(t *testing.T) {
		t.Parallel()
		parts := []contextPart{
			{title: "story", content: strings.Repeat("s", 300), priority: priorityStory},
			{title: "src", content: big, priority: prioritySource},
		}
		out := truncateParts(parts, 320)
		assert.Equal(t, "", out[1].content, "код удалён целиком")
		assert.Equal(t, 300, len(out[0].content))
	})

	t.Run("все секции пустые — цикл завершается", func(t *testing.T) {
		t.Parallel()
		parts := []contextPart{{title: strings.Repeat("т", 50), content: "", priority: 1}}
		out := truncateParts(parts, 10)
		assert.Equal(t, "", out[0].content)
	})

	t.Run("итог не превышает лимит", func(t *testing.T) {
		t.Parallel()
		parts := []contextPart{
			{title: "a", content: big, priority: 3},
			{title: "b", content: big, priority: 2},
			{title: "c", content: big, priority: 1},
		}
		out := truncateParts(parts, 2000)
		sum := 0
		for _, p := range out {
			sum += estimateTokens(p.title) + estimateTokens(p.content)
		}
		assert.LessOrEqual(t, sum, 2000)
	})
}

// -------------------------- BuildForStory ----------------------------

// TestContextBuilder_BuildForStory_Full — полная сборка из фикстур:
// история, требования, архитектура и код проекта.
func TestContextBuilder_BuildForStory_Full(t *testing.T) {
	t.Parallel()
	story := fixtureArtifact(t, "valid_story.md")
	store := storyMocks(story,
		[]*domain.Artifact{fixtureArtifact(t, "valid_requirements.md")},
		[]*domain.Artifact{fixtureArtifact(t, "valid_architecture.md")})

	b := NewContextBuilder(store)
	b.SetSourceDir(testutil.CopyProject(t, "projects/go_project"))

	messages, err := b.BuildForStory(story.ID, ContextOptions{MaxTokens: 4000})

	require.NoError(t, err)
	all := joinMessageContents(messages)
	assert.Equal(t, "system", messages[0].Role)
	assert.Contains(t, all, "входить по логину и паролю")
	assert.Contains(t, all, "Пароль не короче 8 символов")
	assert.Contains(t, all, "хранилище сессий")
	assert.Contains(t, all, "func Help()")

	report := b.LastReport()
	assert.Equal(t, 4000, report.MaxTokens)
	assert.LessOrEqual(t, report.UsedTokens, 4000)
	assert.Equal(t, ModeFull, sectionMode(report, "story"))
	assert.Equal(t, ModeFull, sectionMode(report, "architecture"))
	assert.Equal(t, ModeFull, sectionMode(report, "requirements"))
	store.AssertExpectations(t)
}

// TestContextBuilder_BuildForStory_Partial — отсутствие архитектуры и
// требований не ошибка: секции помечаются как omitted.
func TestContextBuilder_BuildForStory_Partial(t *testing.T) {
	t.Parallel()
	story := fixtureArtifact(t, "valid_story.md")
	store := storyMocks(story, nil, nil)
	b := NewContextBuilder(store)

	messages, err := b.BuildForStory(story.ID)

	require.NoError(t, err)
	assert.Len(t, messages, 2, "system + история")
	assert.Equal(t, ModeOmitted, sectionMode(b.LastReport(), "architecture"))
	assert.Equal(t, ModeOmitted, sectionMode(b.LastReport(), "requirements"))
}

// TestContextBuilder_BuildForStory_Errors — история не найдена, не история,
// не помещается в лимит; сбой ListByStage не критичен.
func TestContextBuilder_BuildForStory_Errors(t *testing.T) {
	t.Parallel()

	t.Run("история не найдена", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("not found")
		store := new(mocks.MockArtifactStore)
		store.On("Load", "story_x").Return(nil, boom)
		_, err := NewContextBuilder(store).BuildForStory("story_x")
		require.Error(t, err)
		assert.ErrorIs(t, err, boom)
		assert.Contains(t, err.Error(), "story_x")
	})

	t.Run("артефакт не является историей", func(t *testing.T) {
		t.Parallel()
		store := new(mocks.MockArtifactStore)
		store.On("Load", "epic_001").Return(fixtureArtifact(t, "valid_epic.md"), nil)
		_, err := NewContextBuilder(store).BuildForStory("epic_001")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "не является историей")
	})

	t.Run("история больше лимита", func(t *testing.T) {
		t.Parallel()
		story := testutil.NewArtifact(testutil.WithID("story_big"), testutil.WithType(domain.ArtifactStory),
			testutil.WithContent(testutil.LargeContent(8)))
		store := storyMocks(story, nil, nil)
		_, err := NewContextBuilder(store).BuildForStory("story_big", ContextOptions{MaxTokens: 100})
		require.Error(t, err)
		assert.ErrorIs(t, err, ErrStoryTooLarge)
	})

	t.Run("ошибка ListByStage игнорируется", func(t *testing.T) {
		t.Parallel()
		story := fixtureArtifact(t, "valid_story.md")
		store := new(mocks.MockArtifactStore)
		store.On("Load", story.ID).Return(story, nil)
		store.On("ListByStage", mock.Anything).Return(nil, errors.New("fail"))
		messages, err := NewContextBuilder(store).BuildForStory(story.ID)
		require.NoError(t, err)
		assert.Len(t, messages, 2)
	})
}

// TestContextBuilder_BuildForStory_PriorityTruncation — при нехватке
// бюджета история цела, а архитектура и требования сжимаются; итог в лимите.
func TestContextBuilder_BuildForStory_PriorityTruncation(t *testing.T) {
	t.Parallel()
	story := testutil.NewArtifact(testutil.WithID("story_001"), testutil.WithType(domain.ArtifactStory),
		testutil.WithTitle("История"), testutil.WithContent("Реализовать вход."))
	arch := testutil.NewArtifact(testutil.WithID("arch"), testutil.WithType(domain.Architecture),
		testutil.WithTitle("Арх"), testutil.WithContent(strings.Repeat("A", 1500)))
	req := testutil.NewArtifact(testutil.WithID("req"), testutil.WithType(domain.Requirement),
		testutil.WithTitle("Тр"), testutil.WithContent(strings.Repeat("R", 3000)))
	store := storyMocks(story, []*domain.Artifact{req}, []*domain.Artifact{arch})

	b := NewContextBuilder(store)
	messages, err := b.BuildForStory("story_001", ContextOptions{MaxTokens: 700})

	require.NoError(t, err)
	all := joinMessageContents(messages)
	assert.Contains(t, all, "Реализовать вход.", "история не обрезается")
	assert.NotContains(t, all, strings.Repeat("R", 1000), "требования обрезаны сильнее всех")

	r := b.LastReport()
	assert.LessOrEqual(t, r.UsedTokens, 700)
	assert.Equal(t, ModeFull, sectionMode(r, "story"))
	assert.NotEqual(t, ModeFull, sectionMode(r, "requirements"))
}

// TestContextBuilder_BuildForStory_CustomPriority — заданный список
// компонентов отключает остальные.
func TestContextBuilder_BuildForStory_CustomPriority(t *testing.T) {
	t.Parallel()
	story := fixtureArtifact(t, "valid_story.md")
	store := storyMocks(story,
		[]*domain.Artifact{fixtureArtifact(t, "valid_requirements.md")},
		[]*domain.Artifact{fixtureArtifact(t, "valid_architecture.md")})
	b := NewContextBuilder(store)

	messages, err := b.BuildForStory(story.ID, ContextOptions{Priority: []ContextPriority{Requirements}})

	require.NoError(t, err)
	all := joinMessageContents(messages)
	assert.Contains(t, all, "Пароль не короче 8 символов")
	assert.NotContains(t, all, "хранилище сессий", "архитектура отключена")
}

// TestContextBuilder_BuildForStory_FileRelevance — файлы, упомянутые в
// истории, идут первыми; нерелевантные — после и отбрасываются при нехватке места.
func TestContextBuilder_BuildForStory_FileRelevance(t *testing.T) {
	t.Parallel()
	story := fixtureArtifact(t, "valid_story.md") // упоминает main.go и utils.go
	dir := testutil.CopyProject(t, "projects/go_project")

	t.Run("порядок: релевантные первыми", func(t *testing.T) {
		t.Parallel()
		b := NewContextBuilder(storyMocks(story, nil, nil))
		b.SetSourceDir(dir)
		_, err := b.BuildForStory(story.ID, ContextOptions{MaxTokens: 4000})
		require.NoError(t, err)

		files := b.LastReport().Files
		require.Len(t, files, 3)
		rel := map[string]bool{}
		for _, f := range files {
			rel[filepath.Base(f.Path)] = f.Relevant
		}
		assert.True(t, rel["main.go"])
		assert.True(t, rel["utils.go"])
		assert.False(t, rel["other.go"])
		assert.False(t, files[0].Path == "" || !files[0].Relevant, "первый файл — релевантный")
	})

	t.Run("нерелевантный файл не вытесняет релевантные", func(t *testing.T) {
		t.Parallel()
		b := NewContextBuilder(storyMocks(story, nil, nil))
		b.SetSourceDir(dir)
		// Бюджет: история + система (с guard-инструкцией) + обёртка
		// <project_files> + ровно место под небольшой код.
		messages, err := b.BuildForStory(story.ID, ContextOptions{MaxTokens: 750})
		require.NoError(t, err)
		all := joinMessageContents(messages)
		assert.Contains(t, all, "func main()", "первый упомянутый файл включён")
		assert.NotContains(t, all, "func Other()", "нерелевантный файл не попал в контекст")
		assert.LessOrEqual(t, b.LastReport().UsedTokens, 750)
	})

	t.Run("расширения Python", func(t *testing.T) {
		t.Parallel()
		b := NewContextBuilder(storyMocks(story, nil, nil))
		b.SetSourceDir(testutil.CopyProject(t, "projects/python_project"))
		b.SetSourceExtensions([]string{".py"})
		messages, err := b.BuildForStory(story.ID, ContextOptions{MaxTokens: 4000})
		require.NoError(t, err)
		assert.Contains(t, joinMessageContents(messages), "def main()")
	})

	t.Run("чужие расширения игнорируются", func(t *testing.T) {
		t.Parallel()
		b := NewContextBuilder(storyMocks(story, nil, nil))
		b.SetSourceDir(testutil.CopyProject(t, "projects/js_project")) // по умолчанию только .go
		messages, err := b.BuildForStory(story.ID, ContextOptions{MaxTokens: 4000})
		require.NoError(t, err)
		assert.NotContains(t, joinMessageContents(messages), "console.log")
		assert.Empty(t, b.LastReport().Files)
	})
}

// TestContextBuilder_BuildForStory_HugeSource — файл в сотни килобайт
// включается частично и не нарушает лимит.
func TestContextBuilder_BuildForStory_HugeSource(t *testing.T) {
	t.Parallel()
	story := fixtureArtifact(t, "valid_story.md")
	dir := t.TempDir()
	huge := "package main\n\n" + strings.Repeat("// "+testutil.LargeContent(1), 300)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "main.go"), []byte(huge), 0o644))

	b := NewContextBuilder(storyMocks(story, nil, nil))
	b.SetSourceDir(dir)
	_, err := b.BuildForStory(story.ID, ContextOptions{MaxTokens: 1500})

	require.NoError(t, err)
	r := b.LastReport()
	assert.LessOrEqual(t, r.UsedTokens, 1500)
	require.Len(t, r.Files, 1)
	assert.Equal(t, ModePartial, r.Files[0].Mode)
}

// TestContextBuilder_Tokenizer — пользовательский токенизатор определяет
// подсчёт; nil игнорируется; SetMaxTokens(<=0) не меняет лимит.
func TestContextBuilder_Tokenizer(t *testing.T) {
	t.Parallel()
	story := testutil.NewArtifact(testutil.WithID("story_001"), testutil.WithType(domain.ArtifactStory),
		testutil.WithContent("один два три четыре пять"))

	t.Run("слова вместо рун", func(t *testing.T) {
		t.Parallel()
		b := NewContextBuilder(storyMocks(story, nil, nil), wordTokenizer{})
		messages, err := b.BuildForStory("story_001", ContextOptions{MaxTokens: 60})
		require.NoError(t, err)
		total := 0
		for _, m := range messages {
			total += wordTokenizer{}.Count(m.Content)
		}
		assert.Equal(t, total, b.LastReport().UsedTokens, "отчёт считается переданным токенизатором")
	})

	t.Run("nil-токенизатор игнорируется", func(t *testing.T) {
		t.Parallel()
		b := NewContextBuilder(storyMocks(story, nil, nil), nil)
		assert.IsType(t, RuneTokenizer{}, b.tokenizer)
		b.SetTokenizer(nil)
		assert.IsType(t, RuneTokenizer{}, b.tokenizer)
		b.SetTokenizer(wordTokenizer{})
		assert.IsType(t, wordTokenizer{}, b.tokenizer)
	})

	t.Run("SetMaxTokens", func(t *testing.T) {
		t.Parallel()
		b := NewContextBuilder(new(mocks.MockArtifactStore))
		b.SetMaxTokens(-5)
		assert.Equal(t, DefaultMaxTokens, b.maxTokens)
		b.SetMaxTokens(123)
		assert.Equal(t, 123, b.maxTokens)
	})
}

// TestContextBuilder_TokenCache — повторная сборка берёт токены файла
// из кэша; изменение файла и InvalidateCache приводят к пересчёту.
func TestContextBuilder_TokenCache(t *testing.T) {
	t.Parallel()
	story := fixtureArtifact(t, "valid_story.md")
	dir := testutil.CopyProject(t, "projects/go_project")
	b := NewContextBuilder(storyMocks(story, nil, nil))
	b.SetSourceDir(dir)
	build := func() {
		_, err := b.BuildForStory(story.ID, ContextOptions{MaxTokens: 4000})
		require.NoError(t, err)
	}

	build()
	_, misses1 := b.CacheStats()
	assert.Equal(t, 3, misses1, "три файла прочитаны впервые")

	build()
	hits2, misses2 := b.CacheStats()
	assert.Equal(t, misses1, misses2, "повторная сборка — без пересчёта")
	assert.GreaterOrEqual(t, hits2, 3)

	// Изменение файла (меняется размер) инвалидирует запись.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "other.go"), []byte("package main\n\nfunc Other2() {}\n// новое\n"), 0o644))
	build()
	_, misses3 := b.CacheStats()
	assert.Equal(t, misses2+1, misses3)

	// Явная инвалидация конкретного файла и всего кэша.
	b.InvalidateCache(filepath.Join(dir, "main.go"))
	build()
	_, misses4 := b.CacheStats()
	assert.Equal(t, misses3+1, misses4)

	b.InvalidateCache("")
	build()
	_, misses5 := b.CacheStats()
	assert.Equal(t, misses4+3, misses5)
}

// TestFileTokenCache_MissingFile — отсутствующий файл возвращает ошибку.
func TestFileTokenCache_MissingFile(t *testing.T) {
	t.Parallel()
	c := newFileTokenCache()
	_, _, _, err := c.count(filepath.Join(t.TempDir(), "нет.go"), RuneTokenizer{})
	assert.Error(t, err)
}
