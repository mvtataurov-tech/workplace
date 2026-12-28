package storage

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

func newTestProject(name, path string) *domain.Project {
	return &domain.Project{Name: name, RepositoryPath: path}
}

func TestProjectStoreCRUD(t *testing.T) {
	s := NewProjectStore(t.TempDir())

	// Пустое хранилище.
	list, err := s.GetAll()
	require.NoError(t, err)
	assert.Empty(t, list)

	// Create: ID генерируется из названия.
	p := newTestProject("Workplace", "/tmp/workplace")
	require.NoError(t, s.Create(p))
	assert.Equal(t, "proj_workplace", p.ID)

	got, err := s.GetByID(p.ID)
	require.NoError(t, err)
	assert.Equal(t, "Workplace", got.Name)
	assert.Equal(t, "/tmp/workplace", got.RepositoryPath)
	assert.False(t, got.IsActive)

	// Update: поля меняются, IsActive сохраняется.
	require.NoError(t, s.SetActive(p.ID))
	upd := &domain.Project{ID: p.ID, Name: "Workplace 2", RepositoryPath: "/tmp/wp2", Description: "описание"}
	require.NoError(t, s.Update(upd))
	got, err = s.GetByID(p.ID)
	require.NoError(t, err)
	assert.Equal(t, "Workplace 2", got.Name)
	assert.Equal(t, "/tmp/wp2", got.RepositoryPath)
	assert.Equal(t, "описание", got.Description)
	assert.True(t, got.IsActive, "Update не должен сбрасывать флаг активности")

	// Delete.
	require.NoError(t, s.Delete(p.ID))
	_, err = s.GetByID(p.ID)
	assert.True(t, errors.Is(err, ErrNotFound))
	assert.ErrorIs(t, s.Delete(p.ID), ErrNotFound)
	assert.ErrorIs(t, s.Update(upd), ErrNotFound)
}

func TestProjectStoreExplicitIDAndValidation(t *testing.T) {
	s := NewProjectStore(t.TempDir())

	p := &domain.Project{ID: "custom_id", Name: "Проект", RepositoryPath: "/tmp/x"}
	require.NoError(t, s.Create(p))
	assert.Equal(t, "custom_id", p.ID)

	// Дубликат ID.
	err := s.Create(&domain.Project{ID: "custom_id", Name: "Ещё", RepositoryPath: "/tmp/y"})
	assert.ErrorContains(t, err, "уже существует")

	// Невалидные проекты.
	assert.Error(t, s.Create(nil))
	assert.Error(t, s.Create(newTestProject("", "/tmp/x")))
	assert.Error(t, s.Create(newTestProject("Без пути", "")))
	assert.Error(t, s.Update(nil))
}

func TestProjectStoreSetActive(t *testing.T) {
	s := NewProjectStore(t.TempDir())
	a := newTestProject("A", "/tmp/a")
	b := newTestProject("B", "/tmp/b")
	require.NoError(t, s.Create(a))
	require.NoError(t, s.Create(b))

	require.NoError(t, s.SetActive(a.ID))
	require.NoError(t, s.SetActive(b.ID))

	list, err := s.GetAll()
	require.NoError(t, err)
	require.Len(t, list, 2)
	for _, p := range list {
		assert.Equal(t, p.ID == b.ID, p.IsActive, "активен ровно один проект")
	}

	assert.ErrorIs(t, s.SetActive("нет_такого"), ErrNotFound)
}

func TestProjectStoreGetAllSorted(t *testing.T) {
	s := NewProjectStore(t.TempDir())
	for _, id := range []string{"proj_c", "proj_a", "proj_b"} {
		require.NoError(t, s.Create(&domain.Project{ID: id, Name: id, RepositoryPath: "/tmp/" + id}))
	}
	list, err := s.GetAll()
	require.NoError(t, err)
	require.Len(t, list, 3)
	assert.Equal(t, "proj_a", list[0].ID)
	assert.Equal(t, "proj_b", list[1].ID)
	assert.Equal(t, "proj_c", list[2].ID)
}

func TestProjectStorePersistence(t *testing.T) {
	dir := t.TempDir()
	s := NewProjectStore(dir)
	p := newTestProject("Сохранённый", "/tmp/saved")
	require.NoError(t, s.Create(p))
	require.NoError(t, s.SetActive(p.ID))
	assert.Equal(t, filepath.Join(dir, ProjectsFileName), s.Path())

	// Новый экземпляр читает тот же файл.
	s2 := NewProjectStore(dir)
	got, err := s2.GetByID(p.ID)
	require.NoError(t, err)
	assert.Equal(t, "Сохранённый", got.Name)
	assert.True(t, got.IsActive)

	// Пустой dir → DefaultDir.
	assert.Equal(t, filepath.Join(DefaultDir, ProjectsFileName), NewProjectStore("").Path())
}

func TestProjectStoreCorruptFile(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, ProjectsFileName), []byte("{не json"), 0o644))
	s := NewProjectStore(dir)
	_, err := s.GetAll()
	assert.ErrorContains(t, err, "парсинг")
	assert.Error(t, s.Create(newTestProject("X", "/tmp/x")))
}

func TestProjectStoreConcurrent(t *testing.T) {
	s := NewProjectStore(t.TempDir())
	const n = 16
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p := newTestProject("Проект", "/tmp/concurrent")
			if err := s.Create(p); err != nil {
				t.Errorf("Create: %v", err)
				return
			}
			if err := s.SetActive(p.ID); err != nil {
				t.Errorf("SetActive: %v", err)
			}
		}()
	}
	wg.Wait()

	list, err := s.GetAll()
	require.NoError(t, err)
	assert.Len(t, list, n, "все конкурентные создания сохранены")
	active := 0
	for _, p := range list {
		if p.IsActive {
			active++
		}
	}
	assert.Equal(t, 1, active, "активен ровно один проект")
}

func TestProjectStoreMode(t *testing.T) {
	dir := t.TempDir()
	s := NewProjectStore(dir)

	// По умолчанию — production.
	p := newTestProject("Обычный", "/tmp/a")
	require.NoError(t, s.Create(p))
	assert.Equal(t, domain.ModeProduction, p.Mode)

	// Явный stalker сохраняется и переживает перезапуск.
	st := &domain.Project{Name: "Лёгкий", RepositoryPath: "/tmp/b", Mode: domain.ModeStalker}
	require.NoError(t, s.Create(st))
	got, err := NewProjectStore(dir).GetByID(st.ID)
	require.NoError(t, err)
	assert.Equal(t, domain.ModeStalker, got.Mode)

	// Update с пустым режимом сохраняет прежний.
	require.NoError(t, s.Update(&domain.Project{ID: st.ID, Name: "Лёгкий 2", RepositoryPath: "/tmp/b"}))
	got, err = s.GetByID(st.ID)
	require.NoError(t, err)
	assert.Equal(t, domain.ModeStalker, got.Mode)

	// Update с явным режимом переключает.
	require.NoError(t, s.Update(&domain.Project{ID: st.ID, Name: "Лёгкий 2", RepositoryPath: "/tmp/b", Mode: domain.ModeProduction}))
	got, err = s.GetByID(st.ID)
	require.NoError(t, err)
	assert.Equal(t, domain.ModeProduction, got.Mode)

	// Неизвестный режим — ошибка валидации.
	assert.Error(t, s.Create(&domain.Project{Name: "X", RepositoryPath: "/tmp/x", Mode: domain.ProjectMode("turbo")}))
}

// TestProjectStoreModeBackwardCompat — старый projects.json без поля mode
// читается как ModeProduction.
func TestProjectStoreModeBackwardCompat(t *testing.T) {
	dir := t.TempDir()
	legacy := `[{"id":"proj_old","name":"Старый","repository_path":"/tmp/old","description":"","is_active":true}]`
	require.NoError(t, os.WriteFile(filepath.Join(dir, ProjectsFileName), []byte(legacy), 0o644))

	s := NewProjectStore(dir)
	got, err := s.GetByID("proj_old")
	require.NoError(t, err)
	assert.Equal(t, domain.ModeProduction, got.Mode)
	assert.True(t, got.IsActive)
}

func TestGenerateProjectID(t *testing.T) {
	var list []*domain.Project
	assert.Equal(t, "proj_workplace", generateProjectID("Workplace", list))
	assert.Equal(t, "proj_проект_1", generateProjectID("Проект №1", list))
	assert.Equal(t, "proj_project", generateProjectID("  ", list))

	list = append(list, &domain.Project{ID: "proj_workplace"})
	assert.Equal(t, "proj_workplace_2", generateProjectID("Workplace", list))
	list = append(list, &domain.Project{ID: "proj_workplace_2"})
	assert.Equal(t, "proj_workplace_3", generateProjectID("Workplace", list))
}
