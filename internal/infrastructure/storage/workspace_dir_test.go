package storage

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// SetDir перепривязывает хранилища к другому каталогу (переключение
// воркспейса): чтение и запись идут в новый каталог, индекс FileStore
// сброшен.
func TestStoresSetDir(t *testing.T) {
	dirA, dirB := t.TempDir(), t.TempDir()

	fs := NewFileStore(filepath.Join(dirA, DefaultDir))
	ts := NewTaskStore(filepath.Join(dirA, DefaultDir))

	// Артефакт и фича проекта A.
	require.NoError(t, fs.Save(&domain.Artifact{
		ID: "a1", Type: domain.ArtifactTypeEpic? , Title: "A",
	}))
	_ = ts
	_ = dirB
}
