package storage

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

func newTestProjectStore(t *testing.T) (*JSONProjectStore, string) {
	t.Helper()
	dir := t.TempDir()
	return NewJSONProjectStore(dir), dir
}

func TestNewJSONProjectStoreDefaultDir(t *testing.T) {
	s := NewJSONProjectStore("")
	if want := filepath.Join(DefaultDir, ProjectsFile); s.Path() != want {
		t.Fatalf("Path() = %q, хотим %q", s.Path(), want)
	}
}

func TestJSONProjectStoreGetAllEmpty(t *testing.T) {
	s, _ := newTestProjectStore(t)

	projects, err := s.GetAll()
	if err != nil {
		t.Fatalf("GetAll: %v", err)
	}
	if len(projects) != 0 {
		t.Fatalf("хотим пустой список, получили %d проектов", len(projects))
	}
}

func TestJSONProjectStoreCreateAndGetAll(t *testing.T) {
	s, dir := newTestProjectStore(t)

	createdAt := time.Date(2024, 5, 1, 12, 0, 0, 0, time.UTC)
	for _, p := range []*domain.Project{
		{ID: "p-2", Name: "Второй", RepositoryPath: "/repo/two", CreatedAt: createdAt},
		{ID: "p-1", Name: "Первый", Description: "описание", CreatedAt: createdAt},
	} {
		if err := s.Create(p); err != nil {
			t.Fatalf("Create(%s): %v", p.ID, err)
		}
	}

	projects, err := s.GetAll()
	if err != nil {
		t.Fatalf("GetAll: %v", err)
	}
	if len(projects) != 2 {
		t.Fatalf("хотим 2 проекта, получили %d", len(projects))
	}
	// Список отсортирован по ID.
	if projects[0].ID != "p-1" || projects[1].ID != "p-2" {
		t.Fatalf("неверный порядок: %s, %s", projects[0].ID, projects[1].ID)
	}

	p := projects[0]
	if p.Name != "Первый" || p.Description != "описание" || p.RepositoryPath != "" {
		t.Fatalf("проект восстановлен неверно: %+v", p)
	}
	if !p.CreatedAt.Equal(createdAt) {
		t.Fatalf("CreatedAt = %v, хотим %v", p.CreatedAt, createdAt)
	}

	// Файл лежит в .workplace/projects.json внутри папки хранилища.
	if _, err := os.Stat(filepath.Join(dir, ProjectsFile)); err != nil {
		t.Fatalf("файл projects.json не создан: %v", err)
	}
}

func TestJSONProjectStoreCreateSetsCreatedAt(t *testing.T) {
	s, _ := newTestProjectStore(t)

	before := time.Now().UTC()
	if err := s.Create(&domain.Project{ID: "p-1", Name: "Первый"}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	after := time.Now().UTC()

	projects, _ := s.GetAll()
	if projects[0].CreatedAt.Before(before) || projects[0].CreatedAt.After(after) {
		t.Fatalf("CreatedAt = %v, хотим между %v и %v", projects[0].CreatedAt, before, after)
	}
}

func TestJSONProjectStoreCreateValidation(t *testing.T) {
	s, _ := newTestProjectStore(t)

	if err := s.Create(&domain.Project{ID: "", Name: "Без ID"}); err == nil {
		t.Fatal("хотим ошибку валидации для пустого ID")
	}
	if err := s.Create(&domain.Project{ID: "p-1", Name: "  "}); err == nil {
		t.Fatal("хотим ошибку валидации для пустого имени")
	}
}

func TestJSONProjectStoreCreateDuplicate(t *testing.T) {
	s, _ := newTestProjectStore(t)

	if err := s.Create(&domain.Project{ID: "p-1", Name: "Первый"}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	err := s.Create(&domain.Project{ID: "p-1", Name: "Другой"})
	if !errors.Is(err, ErrProjectExists) {
		t.Fatalf("err = %v, хотим ErrProjectExists", err)
	}
}

func TestJSONProjectStoreUpdate(t *testing.T) {
	s, _ := newTestProjectStore(t)

	createdAt := time.Date(2024, 5, 1, 12, 0, 0, 0, time.UTC)
	if err := s.Create(&domain.Project{ID: "p-1", Name: "Первый", CreatedAt: createdAt}); err != nil {
		t.Fatalf("Create: %v", err)
	}

	updated := &domain.Project{
		ID:             "p-1",
		Name:           "Переименованный",
		RepositoryPath: "/repo/one",
		IsActive:       true,
	}
	if err := s.Update(updated); err != nil {
		t.Fatalf("Update: %v", err)
	}

	projects, _ := s.GetAll()
	if len(projects) != 1 {
		t.Fatalf("хотим 1 проект, получили %d", len(projects))
	}
	if projects[0].Name != "Переименованный" || !projects[0].IsActive {
		t.Fatalf("проект не обновлён: %+v", projects[0])
	}
	// CreatedAt сохраняется, если в Update не передан.
	if !projects[0].CreatedAt.Equal(createdAt) {
		t.Fatalf("CreatedAt = %v, хотим %v", projects[0].CreatedAt, createdAt)
	}

	// Обновление несуществующего проекта — ErrNotFound.
	err := s.Update(&domain.Project{ID: "p-404", Name: "Призрак"})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, хотим ErrNotFound", err)
	}
}

func TestJSONProjectStoreDelete(t *testing.T) {
	s, _ := newTestProjectStore(t)

	for _, id := range []string{"p-1", "p-2"} {
		if err := s.Create(&domain.Project{ID: id, Name: id}); err != nil {
			t.Fatalf("Create(%s): %v", id, err)
		}
	}

	if err := s.Delete("p-1"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	projects, _ := s.GetAll()
	if len(projects) != 1 || projects[0].ID != "p-2" {
		t.Fatalf("после удаления осталось %+v", projects)
	}

	err := s.Delete("p-404")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, хотим ErrNotFound", err)
	}
}

func TestJSONProjectStoreSetActive(t *testing.T) {
	s, _ := newTestProjectStore(t)

	for _, id := range []string{"p-1", "p-2"} {
		if err := s.Create(&domain.Project{ID: id, Name: id}); err != nil {
			t.Fatalf("Create(%s): %v", id, err)
		}
	}

	if err := s.SetActive("p-2"); err != nil {
		t.Fatalf("SetActive: %v", err)
	}
	projects, _ := s.GetAll()
	for _, p := range projects {
		wantActive := p.ID == "p-2"
		if p.IsActive != wantActive {
			t.Fatalf("проект %s: IsActive = %v, хотим %v", p.ID, p.IsActive, wantActive)
		}
	}

	err := s.SetActive("p-404")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, хотим ErrNotFound", err)
	}
}

func TestJSONProjectStoreCorruptedFile(t *testing.T) {
	s, dir := newTestProjectStore(t)

	if err := os.WriteFile(filepath.Join(dir, ProjectsFile), []byte("{не json"), 0o644); err != nil {
		t.Fatalf("запись мусора: %v", err)
	}
	_, err := s.GetAll()
	if err == nil {
		t.Fatal("хотим ошибку парсинга битого JSON")
	}
}

// TestJSONProjectStoreConcurrent гоняет параллельные Create и GetAll:
// корректность блокировок проверяется под `go test -race`.
func TestJSONProjectStoreConcurrent(t *testing.T) {
	s, _ := newTestProjectStore(t)

	const n = 20
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			err := s.Create(&domain.Project{
				ID:   fmt.Sprintf("p-%d", i),
				Name: fmt.Sprintf("Проект %d", i),
			})
			if err != nil {
				t.Errorf("Create(p-%d): %v", i, err)
			}
		}(i)
	}
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := s.GetAll(); err != nil {
				t.Errorf("GetAll: %v", err)
			}
		}()
	}
	wg.Wait()

	projects, err := s.GetAll()
	if err != nil {
		t.Fatalf("GetAll: %v", err)
	}
	if len(projects) != n {
		t.Fatalf("хотим %d проектов, получили %d", n, len(projects))
	}
}
