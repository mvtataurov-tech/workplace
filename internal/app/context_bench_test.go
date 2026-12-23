package app

import (
	"fmt"
	"strings"
	"testing"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// --- Фикстуры бенчмарка ContextBuilder ------------------------------------------

// benchContextStore — in-memory реализация contextSource для бенчмарков.
type benchContextStore struct {
	arts []*domain.Artifact
}

func (s *benchContextStore) ListByStage(stage domain.Stage) ([]*domain.Artifact, error) {
	var out []*domain.Artifact
	for _, a := range s.arts {
		if st, err := domain.StageForType(a.Type); err == nil && st == stage {
			out = append(out, a)
		}
	}
	return out, nil
}

func (s *benchContextStore) Load(id string) (*domain.Artifact, error) {
	for _, a := range s.arts {
		if a.ID == id {
			return a, nil
		}
	}
	return nil, fmt.Errorf("not found: %s", id)
}

func benchContextStoreN(n, bodySize int) *benchContextStore {
	store := &benchContextStore{arts: make([]*domain.Artifact, 0, n)}
	body := strings.Repeat("требование с текстом. ", bodySize/23)
	for i := 0; i < n; i++ {
		store.arts = append(store.arts, &domain.Artifact{
			ID:      fmt.Sprintf("requirement_%04d", i),
			Type:    domain.Requirement,
			Title:   fmt.Sprintf("Требование %d", i),
			Status:  domain.Draft,
			Content: body + "\n",
		})
	}
	return store
}

// BenchmarkContextBuilder_50Artifacts — сборка промпта для 50 артефактов
// по ~2 KiB (критерий успеха: <1 с). Токенизатор — руновая эвристика.
func BenchmarkContextBuilder_50Artifacts(b *testing.B) {
	store := benchContextStoreN(50, 2<<10)
	cb := NewContextBuilder(store)
	cb.SetMaxTokens(DefaultMaxTokens)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := cb.BuildForStage(domain.StageRequirements); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkContextBuilder_100Artifacts — 100 артефактов: проверка линейности
// обрезки (truncatePartsWith) на удвоенном объёме.
func BenchmarkContextBuilder_100Artifacts(b *testing.B) {
	store := benchContextStoreN(100, 2<<10)
	cb := NewContextBuilder(store)
	cb.SetMaxTokens(DefaultMaxTokens)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := cb.BuildForStage(domain.StageRequirements); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkContextBuilder_Tiktoken — то же, что _50Artifacts, но с точным
// BPE-токенизатором: цена перехода с эвристики на tiktoken.
func BenchmarkContextBuilder_Tiktoken(b *testing.B) {
	tk, err := NewTiktokenTokenizer("gpt-4o-mini")
	if err != nil {
		b.Skipf("tiktoken недоступен: %v", err)
	}
	store := benchContextStoreN(50, 2<<10)
	cb := NewContextBuilder(store, tk)
	cb.SetMaxTokens(DefaultMaxTokens)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := cb.BuildForStage(domain.StageRequirements); err != nil {
			b.Fatal(err)
		}
	}
}
