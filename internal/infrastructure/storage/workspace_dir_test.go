package storage

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// SetDir перепривязывает хранилище к другому каталогу (переключение
// воркспейса): Dir() обновлён, чтение и запись идут в новый каталог.
func TestFileStoreSetDir(t *testing.T) {
	dirA, dirB := t.TempDir(), t.TempDir()
	s := NewFileStore(filepath.Join(dirA, DefaultDir))
	assert.Equal(t, filepath.Join(dirA, DefaultDir), s.Dir())

	s.SetDir(filepath.Join(dirB, DefaultDir))
	assert.Equal(t, filepath.Join(dirB, DefaultDir), s.Dir())
	assert.NotNil(t, s.index, "индекс пересоздан при перепривязке")

	// Пустое хранилище нового каталога — пустой список без ошибок.
	list, err := s.ListByStage("epic")
	require.NoError(t, err)
	assert.Empty(t, list)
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
