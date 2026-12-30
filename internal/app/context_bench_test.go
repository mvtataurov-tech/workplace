package app

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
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

// noopDependencyAnalyzer — анализатор, не находящий зависимостей:
// базовая линия для бенчмарка стоимости анализа (прежний порядок
// «упоминания → алфавит»).
type noopDependencyAnalyzer struct{}

func (noopDependencyAnalyzer) ExtractDependencies(string) ([]string, error) { return nil, nil }

// depBenchDir — репозиторий с явными зависимостями: 200 плоских файлов
// плюс main.go, импортирующий 5 подкаталогов по 5 файлов.
func depBenchDir(b *testing.B) string {
	const fileCount = 200
	dir := b.TempDir()
	body := []byte("package bench\n\n// заполнитель строки кода.\nvar x = 1\n")
	for i := 0; i < fileCount; i++ {
		p := filepath.Join(dir, fmt.Sprintf("file_%05d.go", i))
		if err := os.WriteFile(p, body, 0o644); err != nil {
			b.Fatal(err)
		}
	}
	var imports strings.Builder
	imports.WriteString("package bench\n\nimport (\n")
	for s := 0; s < 5; s++ {
		sub := fmt.Sprintf("sub_%d", s)
		imports.WriteString(fmt.Sprintf("\t\"./%s\"\n", sub))
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			b.Fatal(err)
		}
		for f := 0; f < 5; f++ {
			p := filepath.Join(dir, sub, fmt.Sprintf("%s_%d.go", sub, f))
			if err := os.WriteFile(p, []byte("package "+sub+"\n"), 0o644); err != nil {
				b.Fatal(err)
			}
		}
	}
	imports.WriteString(")\n\nfunc main() {}\n")
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(imports.String()), 0o644); err != nil {
		b.Fatal(err)
	}
	return dir
}

// BenchmarkContextBuilder_DependencyAnalysis — BuildForStory на репозитории
// с графом зависимостей: цена анализа (критерий приёмки — отсутствие
// значимой деградации относительно прежней схемы «упоминания → алфавит»,
// то есть подбенчмарков «без анализа» и «с анализом»).
//
// Запуск: go test ./internal/app -run '^$' -bench DependencyAnalysis -benchmem
func BenchmarkContextBuilder_DependencyAnalysis(b *testing.B) {
	dir := depBenchDir(b)
	store := &benchContextStore{arts: []*domain.Artifact{{
		ID: "story_001", Type: domain.ArtifactStory, Title: "История",
		Status: domain.Draft, Content: "Измени main.go.\n",
	}}}

	b.Run("без анализа", func(b *testing.B) {
		cb := NewContextBuilder(store)
		cb.SetSourceDir(dir)
		cb.SetDependencyAnalyzer(noopDependencyAnalyzer{})
		cb.SetMaxTokens(DefaultMaxTokens)

		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, err := cb.BuildForStory("story_001"); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("с анализом зависимостей", func(b *testing.B) {
		cb := NewContextBuilder(store)
		cb.SetSourceDir(dir) // дефолтный RegexDependencyAnalyzer
		cb.SetMaxTokens(DefaultMaxTokens)

		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, err := cb.BuildForStory("story_001"); err != nil {
				b.Fatal(err)
			}
		}
	})
}

// BenchmarkContextBuilder_LargeRepository — «большой» репозиторий: 10 000
// файлов по ~3 KiB (~30 МБ на диске). Срез fileList ограничивается
// maxFilesToScan ещё до чтения содержимого, поэтому содержимое в память
// попадает только у файлов усечённого списка: потребление heap стабильно
// (критерий приёмки: ≤ 50–100 МБ независимо от числа файлов в репозитории).
//
// Запуск: go test ./internal/app -run '^$' -bench LargeRepository -benchmem
func BenchmarkContextBuilder_LargeRepository(b *testing.B) {
	const fileCount = 10_000

	dir := b.TempDir()
	body := []byte("package bench\n\n// " + strings.Repeat("заполнитель строки кода. ", 90) + "\n")
	for i := 0; i < fileCount; i++ {
		p := filepath.Join(dir, fmt.Sprintf("file_%05d.go", i))
		if err := os.WriteFile(p, body, 0o644); err != nil {
			b.Fatal(err)
		}
	}

	// История упоминает два файла — они должны войти в контекст первыми.
	store := &benchContextStore{arts: []*domain.Artifact{{
		ID:     "story_001",
		Type:   domain.ArtifactStory,
		Title:  "Большая история",
		Status: domain.Draft,
		Content: "Реализуй механизм авторизации. См. file_00002.go " +
			"и file_00007.go. Остальные файлы репозитория — справочные.\n",
	}}}
	cb := NewContextBuilder(store)
	cb.SetSourceDir(dir)
	cb.SetMaxTokens(DefaultMaxTokens)

	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := cb.BuildForStory("story_001"); err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()

	// Память, удерживаемая после сборки: fileList ограничен,
	// содержимое читается только для файлов усечённого среза.
	runtime.GC()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)

	retainedMB := float64(after.HeapAlloc-before.HeapAlloc) / (1 << 20)
	b.ReportMetric(retainedMB, "retained-MB")
	b.ReportMetric(float64(after.TotalAlloc-before.TotalAlloc)/(1<<20), "total-alloc-MB")
	b.Logf("heap: %.1f МБ до сборки → %.1f МБ после (10 000 файлов по %d Б)",
		float64(before.HeapAlloc)/(1<<20), float64(after.HeapAlloc)/(1<<20), len(body))
}
