package storage

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// saveBatchArtifact — вспомогательное сохранение артефакта в статусе draft.
func saveBatchArtifact(t *testing.T, s *FileStore, id string, typ domain.ArtifactType) {
	t.Helper()
	require.NoError(t, s.Save(&domain.Artifact{
		ID: id, Type: typ, Title: "Заголовок " + id, Status: domain.Draft,
	}))
}

func TestUpdateStatusesBatch(t *testing.T) {
	store := NewFileStore(t.TempDir())
	saveBatchArtifact(t, store, "epic_001", domain.Epic)
	saveBatchArtifact(t, store, "req_001", domain.Requirement)
	saveBatchArtifact(t, store, "req_002", domain.Requirement)

	require.NoError(t, store.UpdateStatuses(map[string]domain.Status{
		"epic_001": domain.Review,
		"req_001":  domain.Approved,
	}))

	for id, want := range map[string]domain.Status{
		"epic_001": domain.Review,
		"req_001":  domain.Approved,
		"req_002":  domain.Draft, // не затронут обновлением
	} {
		a, err := store.Load(id)
		require.NoError(t, err)
		assert.Equal(t, want, a.Status, id)
	}

	// Пустой набор — без ошибок.
	require.NoError(t, store.UpdateStatuses(nil))
}

func TestUpdateStatusesPartialErrors(t *testing.T) {
	store := NewFileStore(t.TempDir())
	saveBatchArtifact(t, store, "epic_001", domain.Epic)
	saveBatchArtifact(t, store, "req_001", domain.Requirement)

	// Ошибки по отдельным ID не прерывают проход и объединяются.
	err := store.UpdateStatuses(map[string]domain.Status{
		"epic_001": domain.Status("bogus"), // недопустимый статус — ошибка save
		"missing":  domain.Approved,        // нет такого артефакта — ошибка load
		"req_001":  domain.Approved,        // корректное обновление применяется
	})
	require.Error(t, err)
	assert.ErrorContains(t, err, "epic_001")
	assert.ErrorContains(t, err, "missing")

	a, err := store.Load("req_001")
	require.NoError(t, err)
	assert.Equal(t, domain.Approved, a.Status, "валидное обновление применено несмотря на ошибки соседей")

	a, err = store.Load("epic_001")
	require.NoError(t, err)
	assert.Equal(t, domain.Draft, a.Status, "статус с ошибкой не изменился")
}
