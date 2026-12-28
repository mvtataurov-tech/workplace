package app

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/storage"
)

// pmFakeGit — фабрика git-инициализаторов для тестов (без настоящего git).
type pmFakeGit struct {
	inited []string
	err    error
}

func (f *pmFakeGit) factory() func(string) RepoInitializer {
	return func(path string) RepoInitializer {
		f.inited = append(f.inited, path)
		return f
	}
}

func (f *pmFakeGit) Init() error { return f.err }

func newProjectManager(t *testing.T) (*ProjectManager, *storage.FileProjectStore) {
	t.Helper()
	store := storage.NewProjectStore(t.TempDir())
	return NewProjectManager(store), store
}

func TestProjectManagerCRUD(t *testing.T) {
	m, _ := newProjectManager(t)

	p := &domain.Project{Name: "Проект", RepositoryPath: "/tmp/repo"}
	require.NoError(t, m.Create(p))
	assert.NotEmpty(t, p.ID, "Create генерирует ID")

	list, err := m.List()
	require.NoError(t, err)
	require.Len(t, list, 1)

	got, err := m.Get(p.ID)
	require.NoError(t, err)
	assert.Equal(t, "Проект", got.Name)

	require.NoError(t, m.Update(&domain.Project{ID: p.ID, Name: "Новое имя", RepositoryPath: "/tmp/repo"}))
	got, err = m.Get(p.ID)
	require.NoError(t, err)
	assert.Equal(t, "Новое имя", got.Name)

	active, err := m.Active()
	require.NoError(t, err)
	assert.Nil(t, active, "активного проекта пока нет")

	require.NoError(t, m.Delete(p.ID))
	_, err = m.Get(p.ID)
	assert.ErrorIs(t, err, storage.ErrNotFound)
}

func TestProjectManagerSelectUpdatesDirs(t *testing.T) {
	m, _ := newProjectManager(t)
	repoDir := t.TempDir()

	builder := NewContextBuilder(nil)
	gen := NewCodeGenerator(nil, nil, nil)
	m.SetContextBuilder(builder)
	m.SetCodeGenerator(gen)

	p := &domain.Project{Name: "Активный", RepositoryPath: repoDir}
	require.NoError(t, m.Create(p))

	res, err := m.Select(p.ID)
	require.NoError(t, err)
	assert.False(t, res.NeedsInit)
	assert.Equal(t, p.ID, res.Project.ID)
	assert.True(t, res.Project.IsActive)

	assert.Equal(t, repoDir, builder.sourceDir, "SourceDir ContextBuilder переключён")
	assert.Equal(t, repoDir, gen.outputDir, "OutputDir CodeGenerator переключён")
	assert.Equal(t, repoDir, gen.builder.sourceDir, "SourceDir CodeGenerator переключён")

	active, err := m.Active()
	require.NoError(t, err)
	require.NotNil(t, active)
	assert.Equal(t, p.ID, active.ID)
}

func TestProjectManagerSelectNeedsInit(t *testing.T) {
	m, _ := newProjectManager(t)
	missing := filepath.Join(t.TempDir(), "нет_такой_папки")

	builder := NewContextBuilder(nil)
	builder.SetSourceDir("/исходный")
	m.SetContextBuilder(builder)

	p := &domain.Project{Name: "Без папки", RepositoryPath: missing}
	require.NoError(t, m.Create(p))

	res, err := m.Select(p.ID)
	require.NoError(t, err)
	assert.True(t, res.NeedsInit, "отсутствующая папка — предложение инициализации")
	assert.Equal(t, "/исходный", builder.sourceDir, "контекст не переключён")

	active, err := m.Active()
	require.NoError(t, err)
	assert.Nil(t, active, "проект не активирован")

	_, err = m.Select("нет_такого_id")
	assert.ErrorIs(t, err, storage.ErrNotFound)
}

func TestProjectManagerInitAndSelect(t *testing.T) {
	m, _ := newProjectManager(t)
	repoDir := filepath.Join(t.TempDir(), "новый_репозиторий")

	g := &pmFakeGit{}
	m.SetGitFactory(g.factory())
	builder := NewContextBuilder(nil)
	m.SetContextBuilder(builder)

	p := &domain.Project{Name: "Новый", RepositoryPath: repoDir}
	require.NoError(t, m.Create(p))

	res, err := m.InitAndSelect(p.ID)
	require.NoError(t, err)
	assert.False(t, res.NeedsInit)

	info, err := os.Stat(repoDir)
	require.NoError(t, err)
	assert.True(t, info.IsDir(), "папка репозитория создана")
	assert.Equal(t, []string{repoDir}, g.inited, "git init вызван в папке проекта")
	assert.Equal(t, repoDir, builder.sourceDir)

	active, err := m.Active()
	require.NoError(t, err)
	require.NotNil(t, active)
	assert.Equal(t, p.ID, active.ID)
}

func TestProjectManagerInitGitError(t *testing.T) {
	m, _ := newProjectManager(t)
	g := &pmFakeGit{err: errors.New("git недоступен")}
	m.SetGitFactory(g.factory())

	p := &domain.Project{Name: "Сбой", RepositoryPath: filepath.Join(t.TempDir(), "repo")}
	require.NoError(t, m.Create(p))

	_, err := m.InitAndSelect(p.ID)
	assert.ErrorContains(t, err, "git init")
	assert.ErrorContains(t, err, "git недоступен")

	active, err := m.Active()
	require.NoError(t, err)
	assert.Nil(t, active, "при сбое инициализации проект не активирован")
}

func TestProjectManagerMode(t *testing.T) {
	m, _ := newProjectManager(t)
	repoDir := t.TempDir()

	// Нет активного проекта — production (обратная совместимость).
	assert.Equal(t, domain.ModeProduction, m.ActiveMode())

	p := &domain.Project{Name: "Режимный", RepositoryPath: repoDir}
	require.NoError(t, m.Create(p))
	assert.Equal(t, domain.ModeProduction, p.Mode, "создание по умолчанию — production")

	_, err := m.Select(p.ID)
	require.NoError(t, err)
	assert.Equal(t, domain.ModeProduction, m.ActiveMode())

	// Переключение режима через Update.
	require.NoError(t, m.Update(&domain.Project{ID: p.ID, Name: p.Name, RepositoryPath: repoDir, Mode: domain.ModeStalker}))
	assert.Equal(t, domain.ModeStalker, m.ActiveMode())

	// Update без режима сохраняет прежний.
	require.NoError(t, m.Update(&domain.Project{ID: p.ID, Name: "Другое имя", RepositoryPath: repoDir}))
	assert.Equal(t, domain.ModeStalker, m.ActiveMode())
	got, err := m.Get(p.ID)
	require.NoError(t, err)
	assert.Equal(t, "Другое имя", got.Name)
}

func TestProjectManagerRestoreActive(t *testing.T) {
	_, store := newProjectManager(t)
	repoDir := t.TempDir()
	p := &domain.Project{Name: "Сохранённый", RepositoryPath: repoDir}
	require.NoError(t, store.Create(p))
	require.NoError(t, store.SetActive(p.ID))

	// Новый менеджер (перезапуск приложения) восстанавливает директории.
	m2 := NewProjectManager(store)
	builder := NewContextBuilder(nil)
	gen := NewCodeGenerator(nil, nil, nil)
	m2.SetContextBuilder(builder)
	m2.SetCodeGenerator(gen)
	require.NoError(t, m2.RestoreActive())
	assert.Equal(t, repoDir, builder.sourceDir)
	assert.Equal(t, repoDir, gen.outputDir)

	// Нет активного проекта — без ошибок и без переключения.
	m3, _ := newProjectManager(t)
	require.NoError(t, m3.RestoreActive())

	// Папка активного проекта исчезла — RestoreActive не падает.
	require.NoError(t, os.RemoveAll(repoDir))
	require.NoError(t, m2.RestoreActive())
}
