package storage

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// --- Фикстуры для бенчмарков ---------------------------------------------------

// benchBody — тело артефакта ~4 KiB: типичный размер требования/истории.
const benchBody = 4 << 10

func benchArtifact(i int, typ domain.ArtifactType) *domain.Artifact {
	return &domain.Artifact{
		ID:      fmt.Sprintf("%s_%04d", typ, i),
		Type:    typ,
		Title:   fmt.Sprintf("Артефакт %d", i),
		Status:  domain.Draft,
		Content: strings.Repeat("текст артефакта. ", benchBody/18) + "\n",
	}
}

// benchFileStore создаёт хранилище с n артефактами: половина requirements,
// половина stories (запрос StageRequirements — выборка 50 %).
func benchFileStore(b *testing.B, n int) (*FileStore, domain.Stage) {
	b.Helper()
	s := NewFileStore(b.TempDir())
	for i := 0; i < n/2; i++ {
		if err := s.Save(benchArtifact(i, domain.Requirement)); err != nil {
			b.Fatalf("save: %v", err)
		}
	}
	for i := 0; i < n/2; i++ {
		if err := s.Save(benchArtifact(i, domain.ArtifactStory)); err != nil {
			b.Fatalf("save: %v", err)
		}
	}
	return s, domain.StageRequirements
}

// --- ListByStage: оптимизированный путь vs наивный ------------------------------

// BenchmarkListByStage — текущая реализация (in-memory индекс + голова файла).
// Прогрев одним вызовом: в бенчмарке измеряется установившийся путь с горячим
// индексом — именно его видит TUI при перерисовках.
func BenchmarkListByStage(b *testing.B) {
	s, stage := benchFileStore(b, 1000)
	if _, err := s.ListByStage(stage); err != nil { // прогрев индекса
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		arts, err := s.ListByStage(stage)
		if err != nil {
			b.Fatal(err)
		}
		_ = arts
	}
}

// BenchmarkListByStageNaive — базовый путь «до оптимизаций»: каждый .md
// читается и парсится целиком, фильтр по этапу после полного Load.
func BenchmarkListByStageNaive(b *testing.B) {
	s, stage := benchFileStore(b, 1000)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		entries, err := os.ReadDir(s.Dir())
		if err != nil {
			b.Fatal(err)
		}
		var matched int
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
				continue
			}
			data, err := os.ReadFile(s.Dir() + "/" + e.Name())
			if err != nil {
				b.Fatal(err)
			}
			a, err := ParseArtifact(data)
			if err != nil {
				b.Fatal(err)
			}
			st, err := domain.StageForType(a.Type)
			if err == nil && st == stage {
				matched++
			}
		}
		_ = matched
	}
}

// BenchmarkListByStageColdIndex — холодный индекс: каждый вызов с новым
// FileStore (первый проход после старта приложения).
func BenchmarkListByStageColdIndex(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		s, stage := benchFileStore(b, 200)
		if _, err := s.ListByStage(stage); err != nil {
			b.Fatal(err)
		}
	}
}

// --- Batch UpdateStatuses --------------------------------------------------------

func BenchmarkUpdateStatus_Loop(b *testing.B) {
	s, _ := benchFileStore(b, 200)
	ids := make([]string, 0, 100)
	for i := 0; i < 100; i++ {
		ids = append(ids, fmt.Sprintf("requirement_%04d", i))
	}
	b.ReportAllocs()
	b.ResetTimer()
	for n := 0; n < b.N; n++ {
		for _, id := range ids {
			if err := s.UpdateStatus(id, domain.Review); err != nil {
				b.Fatal(err)
			}
		}
	}
}

func BenchmarkUpdateStatuses_Batch(b *testing.B) {
	s, _ := benchFileStore(b, 200)
	updates := make(map[string]domain.Status, 100)
	for i := 0; i < 100; i++ {
		updates[fmt.Sprintf("requirement_%04d", i)] = domain.Review
	}
	b.ReportAllocs()
	b.ResetTimer()
	for n := 0; n < b.N; n++ {
		if err := s.UpdateStatuses(updates); err != nil {
			b.Fatal(err)
		}
	}
}
