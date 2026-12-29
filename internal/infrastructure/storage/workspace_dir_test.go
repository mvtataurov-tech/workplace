package storage

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// SetDir перепривязывает FileStore к другому каталогу (переключение
// воркспейса): Dir() обновлён, пути файлов — в новом каталоге, индекс
// пересоздан.
func TestFileStoreSetDir(t *testing.T) {
	dirA, dirB := t.TempDir(), t.TempDir()
	s := NewFileStore(filepath.Join(dirA, DefaultDir))
	assert.Equal(t, filepath.Join(dirA, DefaultDir), s.Dir())

	s.SetDir(filepath.Join(dirB, DefaultDir))
	assert.Equal(t, filepath.Join(dirB, DefaultDir), s.Dir())
	assert.NotNil(t, s.index, "индекс пересоздан при перепривязке")
	assert.Equal(t,
		filepath.Join(dirB, DefaultDir, "x.md"),
		s.path("x"), "пути артефактов — в новом каталоге")

	// Пустое хранилище нового каталога: чтение несуществующего артефакта —
	// ErrNotFound, а не данные старого каталога.
	_, err := s.Load("x")
	assert.ErrorIs(t, err, ErrNotFound)
}

func TestTaskStoreSetDir(t *testing.T) {
	dirA, dirB := t.TempDir(), t.TempDir()
	s := NewTaskStore(filepath.Join(dirA, DefaultDir))

	require.NoError(t, s.SaveFeature(&domain.Feature{
		ID: "f1", Title: "Первая", Status: domain.TaskDraft, Priority: domain.PriorityMedium,
	}))

	s.SetDir(filepath.Join(dirB, DefaultDir))
	assert.Equal(t, filepath.Join(dirB, DefaultDir), s.Dir())

	// В новом каталоге хранилище пусто — данные старого проекта не видны.
	features, err := s.ListFeatures()
	require.NoError(t, err)
	assert.Empty(t, features)

	// Запись идёт в новый каталог.
	require.NoError(t, s.SaveFeature(&domain.Feature{
		ID: "f2", Title: "Вторая", Status: domain.TaskDraft, Priority: domain.PriorityMedium,
	}))
	features, err = s.ListFeatures()
	require.NoError(t, err)
	require.Len(t, features, 1)
	assert.Equal(t, "f2", features[0].ID)

	// Пустой каталог — DefaultDir (.workplace), как в конструкторе.
	s.SetDir("")
	assert.Equal(t, DefaultDir, s.Dir())
}
