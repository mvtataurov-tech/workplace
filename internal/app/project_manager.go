package app

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"

	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/git"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/storage"
)

// RepoInitializer — инициализация git-репозитория (реализация — git.GitManager).
type RepoInitializer interface {
	Init() error
}

// ProjectManager — прикладной сервис управления проектами: CRUD через
// хранилище и переключение активного проекта. Select обновляет рабочие
// директории ContextBuilder (SourceDir) и CodeGenerator (OutputDir и
// SourceDir) на RepositoryPath выбранного проекта. Если папки нет,
// переключение не выполняется: результат помечается NeedsInit, а
// InitAndSelect создаёт папку и выполняет git init.
type ProjectManager struct {
	mu        sync.Mutex // сериализует CRUD и переключение контекста
	store     storage.ProjectStore
	builder   *ContextBuilder // опционально: обновляется при select
	generator *CodeGenerator  // опционально: обновляется при select
	newGit    func(path string) RepoInitializer
	log       *slog.Logger
}

// NewProjectManager создаёт менеджер проектов. git init по умолчанию
// выполняется через git.NewGitManager; в тестах фабрика подменяется
// через SetGitFactory.
func NewProjectManager(store storage.ProjectStore) *ProjectManager {
	return &ProjectManager{
		store:  store,
		newGit: func(path string) RepoInitializer { return git.NewGitManager(path) },
		log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

// SetContextBuilder подключает сборщик контекста, который переключается
// на репозиторий активного проекта.
func (m *ProjectManager) SetContextBuilder(b *ContextBuilder) { m.builder = b }

// SetCodeGenerator подключает генератор кода, который переключается
// на репозиторий активного проекта.
func (m *ProjectManager) SetCodeGenerator(g *CodeGenerator) { m.generator = g }

// SetGitFactory подменяет создание git-менеджера для инициализации
// репозитория (nil игнорируется).
func (m *ProjectManager) SetGitFactory(f func(path string) RepoInitializer) {
	if f != nil {
		m.newGit = f
	}
}

// SetLogger задаёт журнал операций (nil игнорируется).
func (m *ProjectManager) SetLogger(l *slog.Logger) {
	if l != nil {
		m.log = l
	}
}

// List возвращает все проекты.
func (m *ProjectManager) List() ([]*domain.Project, error) { return m.store.GetAll() }

// Get возвращает проект по ID (storage.ErrNotFound, если нет).
func (m *ProjectManager) Get(id string) (*domain.Project, error) { return m.store.GetByID(id) }

// Create добавляет проект; сгенерированный ID записывается в p.
func (m *ProjectManager) Create(p *domain.Project) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.store.Create(p); err != nil {
		return err
	}
	m.log.Info("projects: проект создан", "id", p.ID, "name", p.Name, "path", p.RepositoryPath, "mode", string(p.Mode))
	return nil
}

// Update изменяет название/путь/описание/режим проекта (флаг активности
// сохраняется; пустой Mode оставляет прежний режим).
func (m *ProjectManager) Update(p *domain.Project) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	old, err := m.store.GetByID(p.ID)
	if err != nil {
		return err
	}
	if err := m.store.Update(p); err != nil {
		return err
	}
	m.log.Info("projects: проект обновлён", "id", p.ID, "name", p.Name, "path", p.RepositoryPath)
	if p.Mode != "" && p.Mode != old.Mode {
		m.log.Info("projects: режим работы изменён", "id", p.ID, "from", string(old.Mode), "to", string(p.Mode))
	}
	return nil
}

// ActiveMode возвращает режим активного проекта (нет активного —
// ModeProduction для обратной совместимости).
func (m *ProjectManager) ActiveMode() domain.ProjectMode {
	p, err := m.Active()
	if err != nil || p == nil {
		return domain.ModeProduction
	}
	if p.Mode == "" {
		return domain.ModeProduction
	}
	return p.Mode
}

// Delete удаляет проект.
func (m *ProjectManager) Delete(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.store.Delete(id); err != nil {
		return err
	}
	m.log.Info("projects: проект удалён", "id", id)
	return nil
}

// Active возвращает активный проект (nil — активного нет).
func (m *ProjectManager) Active() (*domain.Project, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.activeLocked()
}

func (m *ProjectManager) activeLocked() (*domain.Project, error) {
	list, err := m.store.GetAll()
	if err != nil {
		return nil, err
	}
	for _, p := range list {
		if p.IsActive {
			return p, nil
		}
	}
	return nil, nil
}

// SelectResult — итог переключения проекта. NeedsInit: папки репозитория
// нет — контекст не переключён, вызывающий предлагает инициализацию
// (InitAndSelect: создание папки + git init).
type SelectResult struct {
	Project   *domain.Project
	NeedsInit bool
}

// Select делает проект активным и обновляет рабочие директории
// приложения. Если папки репозитория нет — возвращает NeedsInit без
// переключения.
func (m *ProjectManager) Select(id string) (*SelectResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.selectLocked(id)
}

func (m *ProjectManager) selectLocked(id string) (*SelectResult, error) {
	p, err := m.store.GetByID(id)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(p.RepositoryPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			m.log.Warn("projects: папка репозитория не найдена — предлагается инициализация",
				"id", id, "path", p.RepositoryPath)
			return &SelectResult{Project: p, NeedsInit: true}, nil
		}
		return nil, fmt.Errorf("projects: доступ к %q: %w", p.RepositoryPath, err)
	}
	if err := m.store.SetActive(id); err != nil {
		return nil, err
	}
	p.IsActive = true
	m.applyDirsLocked(p.RepositoryPath)
	m.log.Info("projects: активный проект переключён", "id", id, "path", p.RepositoryPath, "mode", string(p.Mode))
	return &SelectResult{Project: p}, nil
}

// InitAndSelect создаёт папку репозитория (если её нет), выполняет
// git init и переключает активный проект.
func (m *ProjectManager) InitAndSelect(id string) (*SelectResult, error) {
	if err := m.initRepo(id); err != nil {
		return nil, err
	}
	return m.Select(id)
}

func (m *ProjectManager) initRepo(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	p, err := m.store.GetByID(id)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(p.RepositoryPath, 0o755); err != nil {
		return fmt.Errorf("projects: создание папки %q: %w", p.RepositoryPath, err)
	}
	if err := m.newGit(p.RepositoryPath).Init(); err != nil {
		return fmt.Errorf("projects: git init %q: %w", p.RepositoryPath, err)
	}
	m.log.Info("projects: репозиторий инициализирован", "id", id, "path", p.RepositoryPath)
	return nil
}

// RestoreActive применяет рабочие директории активного проекта при
// старте приложения. Нет активного проекта или папка исчезла — ничего
// не делает.
func (m *ProjectManager) RestoreActive() error {
	m.mu.Lock()
	defer m.mu.Unlock()

	p, err := m.activeLocked()
	if err != nil || p == nil {
		return err
	}
	if _, err := os.Stat(p.RepositoryPath); err != nil {
		m.log.Warn("projects: папка активного проекта недоступна при старте",
			"id", p.ID, "path", p.RepositoryPath, "error", err.Error())
		return nil
	}
	m.applyDirsLocked(p.RepositoryPath)
	return nil
}

// applyDirsLocked переключает ContextBuilder и CodeGenerator на dir.
// Вызывать под m.mu.
func (m *ProjectManager) applyDirsLocked(dir string) {
	if m.builder != nil {
		m.builder.SetSourceDir(dir)
	}
	if m.generator != nil {
		m.generator.SetOutputDir(dir)
		m.generator.SetSourceDir(dir)
	}
}
