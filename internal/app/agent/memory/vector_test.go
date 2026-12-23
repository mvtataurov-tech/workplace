package memory_test

import (
	"context"
	"sort"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/app/agent/memory"
)

// fakeEmbedder — детерминированные 3-мерные векторы без реального API.
type fakeEmbedder struct{}

func (fakeEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, 0, len(texts))
	for _, s := range texts {
		var sum float32
		for _, r := range s {
			sum += float32(r % 97)
		}
		out = append(out, []float32{sum + 1, 1, 0.5})
	}
	return out, nil
}

// memStore — in-memory реализация VectorStore для тестов.
type memStore struct {
	points map[int64]memory.Point
}

func newMemStore() *memStore { return &memStore{points: map[int64]memory.Point{}} }

func (s *memStore) Upsert(_ context.Context, points []memory.Point) error {
	for _, p := range points {
		s.points[p.ID] = p
	}
	return nil
}

func (s *memStore) Search(_ context.Context, vector []float32, limit int) ([]memory.Point, error) {
	var out []memory.Point
	for _, p := range s.points {
		score := float64(0)
		for i := range vector {
			if i < len(p.Vector) {
				score += float64(vector[i] * p.Vector[i])
			}
		}
		p.Score = score
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Score > out[j].Score })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *memStore) Delete(_ context.Context, ids []int64) error {
	for _, id := range ids {
		delete(s.points, id)
	}
	return nil
}

func (s *memStore) Scroll(_ context.Context, offset int64, limit int) ([]memory.Point, error) {
	var out []memory.Point
	for _, p := range s.points {
		if p.ID > offset {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func TestVectorMemory_StoreSearchDeleteList(t *testing.T) {
	store := newMemStore()
	vm := memory.NewVectorMemory(fakeEmbedder{}, store)

	require.NoError(t, vm.Store("stack", "В проекте используется Go 1.21", map[string]any{"tags": []string{"go"}}))
	require.NoError(t, vm.Store("db", "Для тестов нужен PostgreSQL", nil))
	require.Len(t, store.points, 2)

	res, err := vm.Search("Go версии", 5)
	require.NoError(t, err)
	require.Len(t, res, 2)
	for _, e := range res {
		require.NotEmpty(t, e.Key)
	}

	all, err := vm.List()
	require.NoError(t, err)
	require.Len(t, all, 2)

	require.NoError(t, vm.Delete("db"))
	require.Len(t, store.points, 1)

	all, err = vm.List()
	require.NoError(t, err)
	require.Len(t, all, 1)
	require.Equal(t, "stack", all[0].Key)
}

func TestVectorMemory_EmptyKeys(t *testing.T) {
	vm := memory.NewVectorMemory(fakeEmbedder{}, newMemStore())
	require.Error(t, vm.Store("", "контент", nil))
	require.Error(t, vm.Delete(""))
}
