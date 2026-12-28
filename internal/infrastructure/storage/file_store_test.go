package storage

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// =====================================================================
// Тесты сохранения и загрузки.
// =====================================================================

func TestArtifactSaveAndLoad(t *testing.T) {
	store := NewFileStore(t.TempDir())

	artifact := &domain.Artifact{
		ID:      "epic_001",
		Type:    domain.Epic,
		Title:   "Test Epic",
		Content: "# Epic\nContent",
		Status:  domain.Draft,
	}

	err := store.Save(artifact)
	assert.NoError(t, err)

	loaded, err := store.Load("epic_001")
	assert.NoError(t, err)
	assert.Equal(t, artifact.Title, loaded.Title)
	assert.Equal(t, artifact.Content, loaded.Content)
	assert.Equal(t, artifact.Type, loaded.Type)
	assert.Equal(t, artifact.Status, loaded.Status)
}

// TestSaveCreatesMarkdownWithFrontMatter — файл сохраняется как Markdown
// с YAML front-matter.
func TestSaveCreatesMarkdownWithFrontMatter(t *testing.T) {
	dir := t.TempDir()
	store := NewFileStore(dir)

	artifact := &domain.Artifact{
		ID:       "epic_001",
		Type:     domain.Epic,
		Title:    "Система авторизации",
		Content:  "# Эпик\n\nОписание.",
		Status:   domain.Draft,
		Metadata: map[string]string{"author": "tataurov"},
	}
	require.NoError(t, store.Save(artifact))

	// Файл лежит в <dir>/epic_001.md.
	data, err := os.ReadFile(filepath.Join(dir, "epic_001.md"))
	require.NoError(t, err)

	text := string(data)
	assert.True(t, strings.HasPrefix(text, "---\n"), "файл начинается с front-matter")
	assert.Contains(t, text, "id: epic_001")
	assert.Contains(t, text, "type: epic")
	assert.Contains(t, text, "status: draft")
	assert.Contains(t, text, "title: Система авторизации")
	assert.Contains(t, text, "author: tataurov") // метадата
	assert.Contains(t, text, "# Эпик")           // тело Markdown
}

// =====================================================================
// Тесты парсинга YAML front-matter.
// =====================================================================

func TestYAMLFrontMatterParsing(t *testing.T) {
	raw := []byte(`---
id: epic_001
type: epic
status: review
title: Система авторизации
author: tataurov
version: "2"
---

# Эпик

Описание эпика.
`)

	a, err := ParseArtifact(raw)
	require.NoError(t, err)

	// Известные поля заполняют структуру...
	assert.Equal(t, "epic_001", a.ID)
	assert.Equal(t, domain.Epic, a.Type)
	assert.Equal(t, domain.Review, a.Status)
	assert.Equal(t, "Система авторизации", a.Title)

	// ...неизвестные попадают в Metadata.
	assert.Equal(t, "tataurov", a.Metadata["author"])
	assert.Equal(t, "2", a.Metadata["version"])

	// Тело — Markdown после front-matter.
	assert.Contains(t, a.Content, "# Эпик")
	assert.Contains(t, a.Content, "Описание эпика.")
}

func TestParseArtifactErrors(t *testing.T) {
	tests := []struct {
		name string
		raw  string
	}{
		{"без front-matter", "# Просто Markdown\n"},
		{"незакрытый front-matter", "---\nid: x\ntype: epic\nstatus: draft\ntitle: T\n"},
		{"строка без двоеточия", "---\nid: x\nсломанная строка\n---\n"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseArtifact([]byte(tt.raw))
			assert.Error(t, err)
		})
	}
}

// =====================================================================
// Тесты статусов и списков.
// =====================================================================

func TestUpdateStatus(t *testing.T) {
	store := NewFileStore(t.TempDir())

	require.NoError(t, store.Save(&domain.Artifact{
		ID:      "req_001",
		Type:    domain.Requirement,
		Title:   "Требование 1",
		Content: "# REQ",
		Status:  domain.Draft,
	}))

	// Меняем статус draft -> review.
	require.NoError(t, store.UpdateStatus("req_001", domain.Review))

	loaded, err := store.Load("req_001")
	require.NoError(t, err)
	assert.Equal(t, domain.Review, loaded.Status)
	// Остальные поля сохранены.
	assert.Equal(t, "Требование 1", loaded.Title)
}

func TestUpdateStatusInvalid(t *testing.T) {
	store := NewFileStore(t.TempDir())

	require.NoError(t, store.Save(&domain.Artifact{
		ID: "req_001", Type: domain.Requirement,
		Title: "Т", Content: "# REQ", Status: domain.Draft,
	}))

	// Неизвестный статус — ошибка валидации при сохранении.
	err := store.UpdateStatus("req_001", domain.Status("unknown"))
	assert.Error(t, err)
}

func TestListByStage(t *testing.T) {
	store := NewFileStore(t.TempDir())

	artifacts := []*domain.Artifact{
		{ID: "epic_001", Type: domain.Epic, Title: "Эпик 1", Content: "# E", Status: domain.Draft},
		{ID: "req_002", Type: domain.Requirement, Title: "Требование 2", Content: "# R", Status: domain.Draft},
		{ID: "req_001", Type: domain.Requirement, Title: "Требование 1", Content: "# R", Status: domain.Review},
		{ID: "story_001", Type: domain.ArtifactStory, Title: "История 1", Content: "# S", Status: domain.Draft},
	}
	for _, a := range artifacts {
		require.NoError(t, store.Save(a))
	}

	// Требования — два артефакта, отсортированные по ID.
	reqs, err := store.ListByStage(domain.StageRequirements)
	require.NoError(t, err)
	require.Len(t, reqs, 2)
	assert.Equal(t, "req_001", reqs[0].ID)
	assert.Equal(t, "req_002", reqs[1].ID)

	// Эпики — один.
	epics, err := store.ListByStage(domain.StageEpic)
	require.NoError(t, err)
	require.Len(t, epics, 1)
	assert.Equal(t, "epic_001", epics[0].ID)

	// Этап без артефактов — пустой список.
	builds, err := store.ListByStage(domain.StageBuild)
	require.NoError(t, err)
	assert.Empty(t, builds)
}

func TestListByStageEmptyStorage(t *testing.T) {
	// Папка хранилища ещё не существует.
	store := NewFileStore(filepath.Join(t.TempDir(), ".workplace"))

	list, err := store.ListByStage(domain.StageEpic)
	require.NoError(t, err)
	assert.Empty(t, list)
}

func TestLoadNotFound(t *testing.T) {
	store := NewFileStore(t.TempDir())

	_, err := store.Load("missing")
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrNotFound))
}

func TestSaveInvalidArtifact(t *testing.T) {
	store := NewFileStore(t.TempDir())

	// Пустой ID — ошибка валидации.
	err := store.Save(&domain.Artifact{
		Type: domain.Epic, Title: "Без ID", Status: domain.Draft,
	})
	assert.Error(t, err)
}

// TestSaveLockDirError — папку блокировок создать нельзя (TMPDIR указывает
// на обычный файл): Save возвращает ошибку, не повреждая хранилище.
func TestSaveLockDirError(t *testing.T) {
	dir := t.TempDir()
	store := NewFileStore(dir)

	tmpFile := filepath.Join(dir, "tmpfile")
	require.NoError(t, os.WriteFile(tmpFile, nil, 0o600))
	t.Setenv("TMPDIR", tmpFile)

	err := store.Save(&domain.Artifact{
		ID: "epic_lock", Type: domain.Epic, Title: "T", Status: domain.Draft,
	})
	assert.ErrorContains(t, err, "блокировок")
}

// TestSaveLockFileError — по пути файла блокировки лежит каталог:
// flock не захватывается, Save возвращает ошибку.
func TestSaveLockFileError(t *testing.T) {
	store := NewFileStore(t.TempDir())
	a := &domain.Artifact{
		ID: "epic_lockfail", Type: domain.Epic, Title: "T", Status: domain.Draft,
	}

	lockPath := store.lockPath(a.ID)
	require.NoError(t, os.MkdirAll(lockPath, 0o755))
	t.Cleanup(func() { _ = os.RemoveAll(lockPath) })

	err := store.Save(a)
	assert.ErrorContains(t, err, "блокировка")
}

// TestListByStageLoadError — голова файла валидна (type: epic), но полный
// разбор падает (нет id/title): ListByStage возвращает ошибку чтения.
func TestListByStageLoadError(t *testing.T) {
	dir := t.TempDir()
	store := NewFileStore(dir)
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, "broken.md"), []byte("---\ntype: epic\n---\n"), 0o644))

	_, err := store.ListByStage(domain.StageEpic)
	assert.ErrorContains(t, err, "чтение артефакта")
}
