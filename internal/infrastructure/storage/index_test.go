package storage

import (
	"os"
	"testing"
	"time"

	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/stretchr/testify/assert"
)

// stubFileInfo — минимальная реализация os.FileInfo для проверки свежести.
type stubFileInfo struct {
	mod  time.Time
	size int64
}

func (f stubFileInfo) Name() string       { return "stub.md" }
func (f stubFileInfo) Size() int64        { return f.size }
func (f stubFileInfo) Mode() os.FileMode  { return 0o644 }
func (f stubFileInfo) ModTime() time.Time { return f.mod }
func (f stubFileInfo) IsDir() bool        { return false }
func (f stubFileInfo) Sys() interface{}   { return nil }

func TestArtifactIndexFreshness(t *testing.T) {
	ix := newArtifactIndex()
	mod := time.Now()

	// Пустой индекс — промах.
	_, ok := ix.get("a1", stubFileInfo{mod: mod, size: 10})
	assert.False(t, ok)

	// Совпавший отпечаток — попадание.
	ix.put("a1", artifactMeta{stage: domain.StageRequirements, status: domain.Draft, modTime: mod, size: 10})
	m, ok := ix.get("a1", stubFileInfo{mod: mod, size: 10})
	require2(t, ok)
	assert.Equal(t, domain.StageRequirements, m.stage)

	// Изменился размер — устарело.
	_, ok = ix.get("a1", stubFileInfo{mod: mod, size: 11})
	assert.False(t, ok)

	// Изменился mtime — устарело.
	_, ok = ix.get("a1", stubFileInfo{mod: mod.Add(time.Second), size: 10})
	assert.False(t, ok)

	// Инвалидация.
	ix.invalidate("a1")
	_, ok = ix.get("a1", stubFileInfo{mod: mod, size: 10})
	assert.False(t, ok)
}

func TestArtifactIndexNilSafe(t *testing.T) {
	var ix *ArtifactIndex
	ix.put("x", artifactMeta{}) // не паникует
	_, ok := ix.get("x", nil)
	assert.False(t, ok)
	ix.invalidate("x")
}

func require2(t *testing.T, ok bool) {
	t.Helper()
	if !ok {
		t.Fatal("ожидалось попадание индекса")
	}
}
