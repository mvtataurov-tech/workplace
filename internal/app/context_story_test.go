package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// wordTokenizer — «слово = токен» плюс 1 на каждый вызов: неаддитивный
// токенизатор (проверяет контрольный пересчёт итоговой суммы).
type wordTokenizer struct{}

func (wordTokenizer) Count(s string) int { return len(strings.Fields(s)) + 1 }

// countAll — суммарное число токенов сообщений.
func countAll(tk Tokenizer, msgs []llm.Message) int {
	total := 0
	for _, m := range msgs {
		total += tk.Count(m.Content)
	}
	return total
}

// bigStore — хранилище с маленькой историей и большими требованиями/архитектурой.
func bigStore(storyContent string) *mockStore {
	para := func(prefix string, n int) string {
		var sb strings.Builder
		for i := 0; i < n; i++ {
			fmt.Fprintf(&sb, "## %s раздел %d\n\n%s первый абзац %d.\nвторая строка абзаца.\n\n%s подробности %d: %s\n\n",
				prefix, i, prefix, i, prefix, i, strings.Repeat("слово ", 40))
		}
		return sb.String()
	}
	return &mockStore{artifacts: map[domain.Stage][]*domain.Artifact{
		domain.StageStories: {{ID: "story_001", Type: domain.ArtifactStory, Title: "Вход",
			Content: storyContent, Status: domain.Draft}},
		domain.StageRequirements: {{ID: "req_001", Type: domain.Requirement, Title: "Требования",
			Content: para("REQ", 12), Status: domain.Approved}},
		domain.StageArchitecture: {{ID: "arch_001", Type: domain.Architecture, Title: "Архитектура системы",
			Content: para("ARCH", 12), Status: domain.Approved}},
	}}
}

func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(t, os.WriteFile(p, []byte(content), 0o644))
	return p
}

func sectionMode(r ContextReport, name string) string {
	for _, s := range r.Sections {
		if s.Name == name {
			return s.Mode
		}
	}
	return ""
}

// --- Лимит и обрезка ---------------------------------------------------------

func TestBuildForStoryTruncatesRequirementsAndKeepsStory(t *testing.T) {
	const storyText = "Как пользователь, я хочу входить по логину и паролю."
	builder := NewContextBuilder(bigStore(storyText), RuneTokenizer{})

	messages, err := builder.BuildForStory("story_001", ContextOptions{MaxTokens: 2000})
	require.NoError(t, err)

	assert.LessOrEqual(t, countAll(RuneTokenizer{}, messages), 2000)
	all := joinMessageContents(messages)
	assert.Contains(t, all, storyText, "история включена полностью")

	rep := builder.LastReport()
	assert.Equal(t, 2000, rep.MaxTokens)
	assert.Equal(t, countAll(RuneTokenizer{}, messages), rep.UsedTokens)
	assert.Equal(t, ModeFull, sectionMode(rep, "story"))
	assert.NotEqual(t, ModeFull, sectionMode(rep, "requirements"), "требования не помещаются целиком")
}

func TestBuildForStoryPriorityOrder(t *testing.T) {
	store := bigStore("История.")
	builder := NewContextBuilder(store)

	// Лимит, при котором архитектура помещается целиком, требования — нет.
	archFull := utf8.RuneCountInString(joinArtifactContents(store.artifacts[domain.StageArchitecture]))
	max := archFull + 600

	_, err := builder.BuildForStory("story_001", ContextOptions{MaxTokens: max})
	require.NoError(t, err)
	rep := builder.LastReport()
	assert.Equal(t, ModeFull, sectionMode(rep, "architecture"))
	assert.Contains(t, []string{ModeSummary, ModeTruncated, ModeOmitted}, sectionMode(rep, "requirements"))

	// Большой лимит — всё целиком.
	_, err = builder.BuildForStory("story_001", ContextOptions{MaxTokens: 100000})
	require.NoError(t, err)
	rep = builder.LastReport()
	assert.Equal(t, ModeFull, sectionMode(rep, "architecture"))
	assert.Equal(t, ModeFull, sectionMode(rep, "requirements"))
}

func TestBuildForStorySummaryKeepsHeadings(t *testing.T) {
	store := bigStore("История.")
	builder := NewContextBuilder(store)

	reqFull := utf8.RuneCountInString(joinArtifactContents(store.artifacts[domain.StageRequirements]))
	// Архитектуру отключаем, лимит чуть меньше полных требований, но
	// достаточен для краткого содержания.
	messages, err := builder.BuildForStory("story_001", ContextOptions{
		MaxTokens: reqFull - 500,
		Priority:  []ContextPriority{Story, Requirements},
	})
	require.NoError(t, err)

	rep := builder.LastReport()
	require.Equal(t, ModeSummary, sectionMode(rep, "requirements"))
	all := joinMessageContents(messages)
	assert.Contains(t, all, "## REQ раздел 0")
	assert.Contains(t, all, "REQ первый абзац 0.")
	assert.NotContains(t, all, "REQ подробности 0", "подробности в кратком содержании отсутствуют")
	assert.NotContains(t, all, "ARCH", "архитектура отключена")
}

func TestBuildForStoryStoryTooLarge(t *testing.T) {
	store := bigStore(strings.Repeat("длинная история ", 100))
	builder := NewContextBuilder(store)

	_, err := builder.BuildForStory("story_001", ContextOptions{MaxTokens: 200})
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrStoryTooLarge))
}

// Инвариант: при любом лимите контекст не превышает его, а история
// либо полностью включена, либо возвращена ErrStoryTooLarge.
func TestBuildForStoryNeverExceedsLimit(t *testing.T) {
	const storyText = "Реализуй вход. Измени main.go."
	dir := t.TempDir()
	writeFile(t, dir, "main.go", "package main\n\n"+strings.Repeat("func a() {}\n", 80))
	writeFile(t, dir, "other.go", "package main\n\n"+strings.Repeat("func b() {}\n", 80))

	for _, tk := range []Tokenizer{RuneTokenizer{}, wordTokenizer{}} {
		builder := NewContextBuilder(bigStore(storyText), tk)
		builder.SetSourceDir(dir)

		for max := 20; max <= 6000; max += 97 {
			messages, err := builder.BuildForStory("story_001", ContextOptions{MaxTokens: max})
			if err != nil {
				require.True(t, errors.Is(err, ErrStoryTooLarge), "max=%d: %v", max, err)
				continue
			}
			require.LessOrEqual(t, countAll(tk, messages), max, "max=%d (%T)", max, tk)
			require.Contains(t, joinMessageContents(messages), storyText, "max=%d", max)
		}
	}
}

func TestBuildForStoryDeterministic(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"a.go", "b.go", "c.go"} {
		writeFile(t, dir, n, "package main\n"+strings.Repeat("// "+n+"\n", 60))
	}
	builder := NewContextBuilder(bigStore("Измени b.go"))
	builder.SetSourceDir(dir)

	first, err := builder.BuildForStory("story_001", ContextOptions{MaxTokens: 1500})
	require.NoError(t, err)
	for i := 0; i < 5; i++ {
		again, err := builder.BuildForStory("story_001", ContextOptions{MaxTokens: 1500})
		require.NoError(t, err)
		assert.Equal(t, first, again)
	}
}

func TestBuildForStoryDefaultsToBuilderLimit(t *testing.T) {
	builder := NewContextBuilder(bigStore("История."))
	builder.SetMaxTokens(1200)

	messages, err := builder.BuildForStory("story_001")
	require.NoError(t, err)
	assert.LessOrEqual(t, countAll(RuneTokenizer{}, messages), 1200)
}

// --- Файлы кода и релевантность ---------------------------------------------------

func TestBuildForStoryRelevantFilesWinUnderPressure(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "aaa.go", "package main\n// AAA\n"+strings.Repeat("var a = 1\n", 100))
	writeFile(t, dir, "main.go", "package main\n// MAIN\nfunc main() {}\n")
	writeFile(t, dir, "zzz.go", "package main\n// ZZZ\n"+strings.Repeat("var z = 1\n", 100))

	// Требований/архитектуры нет — весь остаток отдаётся коду.
	store := &mockStore{artifacts: map[domain.Stage][]*domain.Artifact{
		domain.StageStories: {{ID: "story_001", Type: domain.ArtifactStory, Title: "Вход",
			Content: "Измени main.go", Status: domain.Draft}},
	}}
	builder := NewContextBuilder(store)
	builder.SetSourceDir(dir)

	// Бюджета хватает на main.go целиком и на небольшую часть следующего
	// (с учётом guard-инструкции в системном промпте и обёртки
	// <project_files> вокруг секций).
	messages, err := builder.BuildForStory("story_001", ContextOptions{MaxTokens: 560})
	require.NoError(t, err)
	assert.LessOrEqual(t, countAll(RuneTokenizer{}, messages), 560)

	all := joinMessageContents(messages)
	assert.Contains(t, all, "// MAIN", "упомянутый файл включён первым и целиком")
	assert.Contains(t, all, "func main() {}")

	rep := builder.LastReport()
	require.NotEmpty(t, rep.Files)
	assert.Equal(t, "main.go", rep.Files[0].Path)
	assert.True(t, rep.Files[0].Relevant)
	assert.Equal(t, ModeFull, rep.Files[0].Mode)
	assert.Equal(t, ModePartial, sectionMode(rep, "code"))

	// Файл, не влезший целиком, включён частично и помечен.
	assert.Contains(t, all, "// …(обрезано)")
	assert.NotContains(t, all, strings.Repeat("var a = 1\n", 100))
}

func TestBuildForStoryCodeOmittedWhenNoBudget(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "main.go", "package main\n")

	store := bigStore("История.")
	builder := NewContextBuilder(store)
	builder.SetSourceDir(dir)

	full := len(joinArtifactContents(store.artifacts[domain.StageArchitecture])) +
		len(joinArtifactContents(store.artifacts[domain.StageRequirements])) + 400
	_, err := builder.BuildForStory("story_001", ContextOptions{MaxTokens: full / 3})
	require.NoError(t, err)
	assert.Equal(t, ModeOmitted, sectionMode(builder.LastReport(), "code"))
}

func TestBuildForStoryCustomPriorityCodeFirst(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "main.go", "package main\n// MAIN\n")
	builder := NewContextBuilder(bigStore("Измени main.go"))
	builder.SetSourceDir(dir)

	// Код важнее архитектуры и требований: он получает бюджет первым.
	messages, err := builder.BuildForStory("story_001", ContextOptions{
		MaxTokens: 500,
		Priority:  []ContextPriority{Story, Code, Architecture, Requirements},
	})
	require.NoError(t, err)
	assert.Contains(t, joinMessageContents(messages), "// MAIN")
	assert.Equal(t, ModeFull, sectionMode(builder.LastReport(), "code"))
}

func TestGetRelevantFiles(t *testing.T) {
	builder := NewContextBuilder(newStoryStore())

	story := domain.Story{Content: "Измени main.go и utils.go"}
	files := []string{"main.go", "utils.go", "other.go"}
	relevant := builder.GetRelevantFiles(story, files)

	assert.Contains(t, relevant, "main.go")
	assert.Contains(t, relevant, "utils.go")
	assert.NotContains(t, relevant, "other.go")
}

func TestGetRelevantFilesMatching(t *testing.T) {
	builder := NewContextBuilder(newStoryStore())
	files := []string{"cmd/app/main.go", "internal/domain.go", "internal/app/utils.go", "README.md"}

	// Порядок — по первому упоминанию; «main.go» не совпадает с «domain.go».
	got := builder.GetRelevantFiles(domain.Story{
		Title:   "Правка utils.go",
		Content: "Затем main.go. Подробности — в README.md.",
	}, files)
	assert.Equal(t, []string{"internal/app/utils.go", "cmd/app/main.go", "README.md"}, got)

	// Подстрока в имени не считается упоминанием.
	got = builder.GetRelevantFiles(domain.Story{Content: "поправь main.go"}, []string{"domain.go", "xmain.go"})
	assert.Empty(t, got)

	// Путь с каталогом.
	got = builder.GetRelevantFiles(domain.Story{Content: "см. internal/app/utils.go."}, files)
	assert.Equal(t, []string{"internal/app/utils.go"}, got)

	// Нет упоминаний — пусто.
	assert.Empty(t, builder.GetRelevantFiles(domain.Story{Content: "без файлов"}, files))
}

// --- Кэш ------------------------------------------------------------------------------

func TestFileTokenCache(t *testing.T) {
	dir := t.TempDir()
	path := writeFile(t, dir, "main.go", "package main\n")
	writeFile(t, dir, "other.go", "package main\n// other\n")

	builder := NewContextBuilder(bigStore("Измени main.go"))
	builder.SetSourceDir(dir)
	opts := ContextOptions{MaxTokens: 100000}

	_, err := builder.BuildForStory("story_001", opts)
	require.NoError(t, err)
	hits, misses := builder.CacheStats()
	assert.Equal(t, 0, hits)
	assert.Equal(t, 2, misses, "оба файла посчитаны впервые")

	// Повторная сборка — всё из кэша.
	messages, err := builder.BuildForStory("story_001", opts)
	require.NoError(t, err)
	hits, misses = builder.CacheStats()
	assert.Equal(t, 2, hits)
	assert.Equal(t, 2, misses)
	assert.Contains(t, joinMessageContents(messages), "package main", "содержимое читается и при попадании в кэш")

	// Файл изменён — запись инвалидируется, содержимое свежее.
	require.NoError(t, os.WriteFile(path, []byte("package main\n// изменён, новая версия\n"), 0o644))
	messages, err = builder.BuildForStory("story_001", opts)
	require.NoError(t, err)
	hits, misses = builder.CacheStats()
	assert.Equal(t, 3, hits, "other.go — из кэша")
	assert.Equal(t, 3, misses, "main.go — пересчитан")
	assert.Contains(t, joinMessageContents(messages), "новая версия")

	// Изменение с тем же размером, но другим mtime тоже инвалидирует.
	require.NoError(t, os.WriteFile(path, []byte("package main\n// изменён, новая версия\n"), 0o644))
	require.NoError(t, os.Chtimes(path, time.Now(), time.Now().Add(time.Hour)))
	_, err = builder.BuildForStory("story_001", opts)
	require.NoError(t, err)
	_, misses = builder.CacheStats()
	assert.Equal(t, 4, misses)

	// Ручной сброс.
	builder.InvalidateCache("")
	_, err = builder.BuildForStory("story_001", opts)
	require.NoError(t, err)
	_, misses = builder.CacheStats()
	assert.Equal(t, 6, misses)
}

func TestSetTokenizerResetsCache(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "main.go", "package main\n")
	builder := NewContextBuilder(bigStore("Измени main.go"))
	builder.SetSourceDir(dir)

	_, err := builder.BuildForStory("story_001", ContextOptions{MaxTokens: 100000})
	require.NoError(t, err)
	builder.SetTokenizer(wordTokenizer{})
	_, err = builder.BuildForStory("story_001", ContextOptions{MaxTokens: 100000})
	require.NoError(t, err)
	_, misses := builder.CacheStats()
	assert.Equal(t, 2, misses, "после смены токенизатора файл пересчитан")
}

// --- Вспомогательные функции ---------------------------------------------------

func TestSummarizeMarkdown(t *testing.T) {
	text := "Вступление.\nвторая строка\n\nещё абзац\n\n# Раздел 1\n\nПервый абзац.\nпродолжение\n\nВторой абзац\n\n## Раздел 2\nсразу текст\n\nхвост"
	assert.Equal(t,
		"Вступление.\nвторая строка\n\n# Раздел 1\nПервый абзац.\nпродолжение\n\n## Раздел 2\nсразу текст",
		summarizeMarkdown(text))
}

func TestTruncateToTokens(t *testing.T) {
	b := NewContextBuilder(newStoryStore())

	assert.Equal(t, "коротко", b.truncateToTokens("коротко", 50, "…"))

	text := strings.Repeat("строка кода\n", 50)
	cut := b.truncateToTokens(text, 100, "\n// …")
	assert.LessOrEqual(t, RuneTokenizer{}.Count(cut), 100)
	assert.True(t, strings.HasSuffix(cut, "\n// …"))
	assert.True(t, strings.HasPrefix(text, strings.TrimSuffix(cut, "\n// …")))

	// Бюджета не хватает даже на маркер.
	assert.Equal(t, "", b.truncateToTokens(text, 3, "\n// …(обрезано)"))
}
