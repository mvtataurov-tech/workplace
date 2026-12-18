package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/parser"
)

// countingAnalyzer — обёртка CodeAnalyzer, считающая вызовы AnalyzeDir:
// позволяет проверить, что кэш действительно не пересканирует проект.
type countingAnalyzer struct {
	inner parser.CodeAnalyzer
	calls int
}

func (c *countingAnalyzer) AnalyzeDir(dir string, extensions []string) (*parser.ProjectMap, error) {
	c.calls++
	return c.inner.AnalyzeDir(dir, extensions)
}

func (c *countingAnalyzer) GetFileSummary(path string) (*parser.FileSummary, error) {
	return c.inner.GetFileSummary(path)
}

// --- Кэш с инвалидацией по mtime ---------------------------------------------------

func TestCodeAnalyzerServiceCachesByMtime(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "a.go", "package main\n\n// Alpha делает дело.\nfunc Alpha() {}\n")
	writeFile(t, dir, "b.go", "package main\n\n// Beta делает другое.\nfunc Beta() {}\n")

	analyzer := &countingAnalyzer{inner: parser.NewGoAnalyzer()}
	svc := NewCodeAnalyzerService(analyzer)

	// Первое сканирование.
	require.NoError(t, svc.EnsureMapUpdated(dir))
	pmap, err := svc.GetProjectMap()
	require.NoError(t, err)
	assert.Len(t, pmap.Files, 2)
	assert.Equal(t, 1, analyzer.calls)

	// Повтор — кэш свежий (mtime не менялись), пересканирования нет.
	require.NoError(t, svc.EnsureMapUpdated(dir))
	assert.Equal(t, 1, analyzer.calls, "неизменённая директория — без рескана")

	// Файл изменён (содержимое + mtime) → инвалидация.
	writeFile(t, dir, "a.go", "package main\n\n// Alpha v2.\nfunc Alpha() {}\nfunc Gamma() {}\n")
	require.NoError(t, svc.EnsureMapUpdated(dir))
	assert.Equal(t, 2, analyzer.calls)

	pmap, err = svc.GetProjectMap()
	require.NoError(t, err)
	gamma := false
	for _, f := range pmap.Files {
		for _, fn := range f.Functions {
			if fn.Name == "Gamma" {
				gamma = true
			}
		}
	}
	assert.True(t, gamma, "карта содержит новую функцию")

	// Тот же размер файла, но другой mtime → тоже инвалидация.
	require.NoError(t, os.Chtimes(filepath.Join(dir, "b.go"), time.Now(), time.Now().Add(time.Hour)))
	require.NoError(t, svc.EnsureMapUpdated(dir))
	assert.Equal(t, 3, analyzer.calls, "изменение mtime — рескан")

	// Новый файл → инвалидация.
	writeFile(t, dir, "c.go", "package main\n\nfunc Delta() {}\n")
	require.NoError(t, svc.EnsureMapUpdated(dir))
	assert.Equal(t, 4, analyzer.calls)
}

func TestCodeAnalyzerServiceErrors(t *testing.T) {
	// Карта не построена.
	fresh := NewCodeAnalyzerService(nil)
	_, err := fresh.GetProjectMap()
	require.ErrorIs(t, err, ErrMapNotBuilt)

	// Пустая директория.
	require.Error(t, fresh.EnsureMapUpdated(""))

	// Несуществующая директория.
	require.Error(t, fresh.EnsureMapUpdated(filepath.Join(os.TempDir(), "no_such_wp_dir_42")))
}

// --- Интеграция с BuildForStory ------------------------------------------------------

func TestBuildForStoryWithASTAnalysis(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "auth.go", `package main

// User — пользователь системы.
type User struct{ ID string }

// ValidateUser проверяет учётные данные.
func ValidateUser(id, secret string) bool { return len(secret) > 0 }
`)
	writeFile(t, dir, "filler.go", "package main\n\nconst FILLER_MARKER = \"x\"\n\n"+strings.Repeat("// filler line\n", 200)+"\n")

	store := &mockStore{artifacts: map[domain.Stage][]*domain.Artifact{
		domain.StageStories: {{ID: "story_001", Type: domain.ArtifactStory, Title: "Валидация",
			Content: "Как разработчик, хочу, чтобы функция ValidateUser проверяла секрет.", Status: domain.Draft}},
	}}
	builder := NewContextBuilder(store)
	builder.SetSourceDir(dir)
	builder.SetCodeAnalyzer(NewCodeAnalyzerService(nil))

	messages, err := builder.BuildForStory("story_001", ContextOptions{MaxTokens: 20000, EnableASTAnalysis: true})
	require.NoError(t, err)

	all := joinMessageContents(messages)
	assert.Contains(t, all, "[PROJECT STRUCTURE MAP]", "карта проекта в системном промпте")
	assert.Contains(t, all, "ValidateUser(id, secret string) bool", "сигнатура в карте")

	// Умный отбор: история упоминает ValidateUser → полный код только auth.go.
	rep := builder.LastReport()
	require.Len(t, rep.Files, 1)
	assert.Equal(t, "auth.go", rep.Files[0].Path)
	assert.True(t, rep.Files[0].Relevant)
	assert.NotContains(t, all, "FILLER_MARKER", "filler.go не загружен — экономия токенов")

	// Fallback: символы не упомянуты → классическое ранжирование (все файлы).
	store2 := &mockStore{artifacts: map[domain.Stage][]*domain.Artifact{
		domain.StageStories: {{ID: "story_001", Type: domain.ArtifactStory, Title: "Правка",
			Content: "Измени filler.go.", Status: domain.Draft}},
	}}
	builder2 := NewContextBuilder(store2)
	builder2.SetSourceDir(dir)
	builder2.SetCodeAnalyzer(NewCodeAnalyzerService(nil))

	_, err = builder2.BuildForStory("story_001", ContextOptions{MaxTokens: 20000, EnableASTAnalysis: true})
	require.NoError(t, err)
	assert.Len(t, builder2.LastReport().Files, 2, "без упоминаний символов — все файлы в контексте")
}

func TestBuildForStoryASTDisabledByDefault(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "main.go", "package main\n\n// Ok делает дело.\nfunc Ok() {}\n")

	store := &mockStore{artifacts: map[domain.Stage][]*domain.Artifact{
		domain.StageStories: {{ID: "story_001", Type: domain.ArtifactStory, Title: "Правка",
			Content: "Измени main.go.", Status: domain.Draft}},
	}}
	builder := NewContextBuilder(store)
	builder.SetSourceDir(dir)
	builder.SetCodeAnalyzer(NewCodeAnalyzerService(nil))

	// Флаг не включён — карта проекта в промпт не попадает (обратная совместимость).
	messages, err := builder.BuildForStory("story_001", ContextOptions{MaxTokens: 20000})
	require.NoError(t, err)
	assert.NotContains(t, joinMessageContents(messages), "[PROJECT STRUCTURE MAP]")
}
