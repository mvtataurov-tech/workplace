// Package testutil — вспомогательные функции для тестов: фабрики
// артефактов, генераторы больших данных и загрузка фикстур из testdata.
package testutil

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// NewArtifact создаёт валидный тестовый артефакт (эпик в статусе draft);
// опции переопределяют отдельные поля.
func NewArtifact(opts ...func(*domain.Artifact)) *domain.Artifact {
	a := &domain.Artifact{
		ID:       "test_001",
		Type:     domain.Epic,
		Title:    "Test Epic",
		Content:  "# Test Epic\n\nTest content",
		Status:   domain.Draft,
		Metadata: map[string]string{"author": "test-user"},
	}
	for _, opt := range opts {
		opt(a)
	}
	return a
}

// WithID задаёт идентификатор.
func WithID(id string) func(*domain.Artifact) {
	return func(a *domain.Artifact) { a.ID = id }
}

// WithTitle задаёт заголовок.
func WithTitle(title string) func(*domain.Artifact) {
	return func(a *domain.Artifact) { a.Title = title }
}

// WithStatus задаёт статус.
func WithStatus(status domain.Status) func(*domain.Artifact) {
	return func(a *domain.Artifact) { a.Status = status }
}

// WithType задаёт тип артефакта.
func WithType(t domain.ArtifactType) func(*domain.Artifact) {
	return func(a *domain.Artifact) { a.Type = t }
}

// WithContent задаёт тело артефакта.
func WithContent(content string) func(*domain.Artifact) {
	return func(a *domain.Artifact) { a.Content = content }
}

// WithMetadata заменяет метаданные.
func WithMetadata(md map[string]string) func(*domain.Artifact) {
	return func(a *domain.Artifact) { a.Metadata = md }
}

// LargeContent возвращает текст размером не менее sizeKB килобайт —
// для проверки лимитов токенов и размеров.
func LargeContent(sizeKB int) string {
	const base = "Lorem ipsum dolor sit amet, consectetur adipiscing elit.\n"
	return strings.Repeat(base, (sizeKB*1024)/len(base)+1)
}

// TestdataDir возвращает абсолютный путь к internal/testdata.
func TestdataDir() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "testdata")
}

// Fixture читает файл фикстуры относительно internal/testdata
// (например, "artifacts/valid_epic.md").
func Fixture(t testing.TB, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(TestdataDir(), filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("testutil: фикстура %q: %v", rel, err)
	}
	return string(data)
}

// CopyProject копирует проект-фикстуру (например, "projects/go_project")
// во временную папку теста и возвращает её путь.
func CopyProject(t testing.TB, rel string) string {
	t.Helper()
	src := filepath.Join(TestdataDir(), filepath.FromSlash(rel))
	dst := t.TempDir()

	err := filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		r, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, r)
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
	if err != nil {
		t.Fatalf("testutil: копирование проекта %q: %v", rel, err)
	}
	return dst
}
