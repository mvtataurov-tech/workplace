package app

import (
	"errors"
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

// =====================================================================
// Приоритизация контекста по зависимостям (DependencyAnalyzer).
// =====================================================================

// depProject — фикстура «проект с зависимостями»:
//
//	main.go (упомянут в истории) → ./store → ./cache → ./deep (3-й уровень)
//	aa_free.go — независимый файл (алфавитно ПЕРВЫЙ, но без зависимостей).
//
// Ожидаемый порядок ранжирования: main.go, store.go, cache.go, aa_free.go
// (deep.go отсечён глубиной BFS = 2).
func depProject(t *testing.T, dir string) {
	t.Helper()
	writeFile(t, dir, "main.go", "package main\n\nimport (\n\t\"./store\"\n)\n\nfunc main() { store.Run() }\n")
	writeFile(t, dir, "store/store.go", "package store\n\nimport \"./cache\"\n\n// Run — точка входа хранилища.\nfunc Run() string { return cache.Get() }\n")
	writeFile(t, dir, "store/cache/cache.go", "package cache\n\nimport \"./deep\"\n\n// Get — значение из глубокого пакета.\nfunc Get() string { return deep.Value }\n")
	writeFile(t, dir, "store/cache/deep/deep.go", "package deep\n\n// Value — константа третьего уровня.\nconst Value = \"deep\"\n")
	writeFile(t, dir, "aa_free.go", "package main\n\n// FREE_MARK — независимый файл.\nfunc Free() {}\n")
}

func depStoryStore() *mockStore {
	return &mockStore{artifacts: map[domain.Stage][]*domain.Artifact{
		domain.StageStories: {{ID: "story_001", Type: domain.ArtifactStory, Title: "Вход",
			Content: "Измени main.go.", Status: domain.Draft}},
	}}
}

// TestBuildForStoryDependencyPriority — зависимые файлы добавляются в
// контекст раньше независимых (дефолтный RegexDependencyAnalyzer):
// цепочка main → store → cache идёт перед алфавитным aa_free.go, а
// зависимости третьего уровня (deep) отсекаются глубиной.
func TestBuildForStoryDependencyPriority(t *testing.T) {
	dir := t.TempDir()
	depProject(t, dir)

	b := NewContextBuilder(depStoryStore())
	b.SetSourceDir(dir)

	messages, err := b.BuildForStory("story_001", ContextOptions{MaxTokens: 100000})
	require.NoError(t, err)
	assert.LessOrEqual(t, countAll(RuneTokenizer{}, messages), 100000)

	rep := b.LastReport()
	var names []string
	for _, f := range rep.Files {
		names = append(names, f.Path)
	}
	assert.Equal(t, []string{"main.go", "store.go", "cache.go", "aa_free.go"}, names,
		"зависимости упомянутого файла — раньше независимых; deep.go отсечён глубиной")
	assert.True(t, rep.Files[0].Relevant, "первый файл — упомянутый в истории")
}

// TestBuildForStoryDependencyPriorityTokenLimit — лимит MaxTokens
// соблюдается строго при новом порядке: зависимые файлы вытесняют большой
// независимый, итог не превышает лимит, усечение работает с новым порядком.
func TestBuildForStoryDependencyPriorityTokenLimit(t *testing.T) {
	dir := t.TempDir()
	depProject(t, dir)
	// Независимый файл — большой: при жёстком лимите не поместится.
	writeFile(t, dir, "aa_free.go", "package main\n\n// FREE_MARK — независимый файл.\n"+
		strings.Repeat("// заполнитель строки кода. \n", 80)+"func Free() {}\n")

	b := NewContextBuilder(depStoryStore())
	b.SetSourceDir(dir)

	messages, err := b.BuildForStory("story_001", ContextOptions{MaxTokens: 1200})
	require.NoError(t, err)

	// Лимит соблюдается строго.
	assert.LessOrEqual(t, countAll(RuneTokenizer{}, messages), 1200)

	rep := b.LastReport()
	require.NotEmpty(t, rep.Files)
	assert.Equal(t, "main.go", rep.Files[0].Path)
	assert.Equal(t, ModeFull, rep.Files[0].Mode, "упомянутый файл — первым и целиком")

	// Относительный порядок файлов в отчёте монотонен.
	rank := map[string]int{"main.go": 0, "store.go": 1, "cache.go": 2, "aa_free.go": 3}
	prev := -1
	modes := map[string]string{}
	for _, f := range rep.Files {
		r, ok := rank[f.Path]
		require.True(t, ok, "неизвестный файл %q", f.Path)
		assert.Greater(t, r, prev, "порядок файлов монотонен")
		prev = r
		modes[f.Path] = f.Mode
	}

	// Зависимые файлы вытеснили большой независимый: он усечён или отброшен,
	// а не включён целиком (усечение работает с новым порядком).
	all := joinMessageContents(messages)
	assert.Contains(t, all, "func main()", "упомянутый файл включён")
	assert.Equal(t, ModeFull, modes["main.go"])
	assert.Contains(t, []string{ModePartial, ModeOmitted}, modes["aa_free.go"],
		"независимый файл не поместился целиком")
	if modes["aa_free.go"] == ModePartial {
		assert.Contains(t, all, codeMarker, "частичный файл помечен маркером усечения")
	}
}

// TestBuildForStoryCustomDependencyAnalyzer — пользовательский анализатор
// (SetDependencyAnalyzer) используется для приоритизации: зависимость
// main.go — алфавитно последний zz_free.go, но идёт вторым.
func TestBuildForStoryCustomDependencyAnalyzer(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "aa_free.go", "package main\n\n// AA\n")
	writeFile(t, dir, "main.go", "package main\n\nfunc main() {}\n")
	writeFile(t, dir, "zz_free.go", "package main\n\n// ZZ\n")

	stub := &stubDepAnalyzer{deps: map[string][]string{
		filepath.Join(dir, "main.go"): {filepath.Join(dir, "zz_free.go")},
	}}
	b := NewContextBuilder(depStoryStore())
	b.SetSourceDir(dir)
	b.SetDependencyAnalyzer(stub)

	_, err := b.BuildForStory("story_001", ContextOptions{MaxTokens: 100000})
	require.NoError(t, err)
	assert.Equal(t, []string{"main.go", "zz_free.go", "aa_free.go"},
		fileNames(b.LastReport().Files), "зависимость обгоняет алфавитный порядок")
	assert.Equal(t, []string{
		filepath.Join(dir, "main.go"),
		filepath.Join(dir, "zz_free.go"), // BFS продолжается и от промоутнутой зависимости
	}, stub.calls, "проанализированы упоминание и его зависимость")
}

// TestBuildForStoryDependencyAnalyzerError — graceful degradation: сбой
// анализа файла не ломает сборку, порядок откатывается к алфавитному.
func TestBuildForStoryDependencyAnalyzerError(t *testing.T) {
	dir := t.TempDir()
	depProject(t, dir)

	stub := &stubDepAnalyzer{errs: map[string]error{
		filepath.Join(dir, "main.go"): errors.New("сбой анализа"),
	}}
	b := NewContextBuilder(depStoryStore())
	b.SetSourceDir(dir)
	b.SetDependencyAnalyzer(stub)

	_, err := b.BuildForStory("story_001", ContextOptions{MaxTokens: 100000})
	require.NoError(t, err, "ошибка анализа зависимостей не фатальна")

	assert.Equal(t, []string{"main.go", "aa_free.go"},
		fileNames(b.LastReport().Files), "порядок откатился к алфавитному")
}

// fileNames — базовые имена файлов отчёта (для сравнения порядка).
func fileNames(files []FileReport) []string {
	out := make([]string, 0, len(files))
	for _, f := range files {
		out = append(out, f.Path)
	}
	return out
}
