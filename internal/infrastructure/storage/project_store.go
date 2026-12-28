package storage

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// ProjectsFile — имя JSON-файла хранилища проектов внутри .workplace/.
const ProjectsFile = "projects.json"

// ErrProjectExists — проект с таким ID уже есть в хранилище.
var ErrProjectExists = errors.New("storage: проект уже существует")

// ProjectStore — интерфейс хранилища проектов.
// Реализация: JSONProjectStore (файл .workplace/projects.json).
type ProjectStore interface {
	// Create добавляет новый проект. Ошибка ErrNotFound-совместимая:
	// при пустом ID или имени — ошибка валидации, при дубликате ID —
	// ошибка, оборачивающая ErrProjectExists.
	Create(p *domain.Project) error

	// GetAll возвращает все проекты, отсортированные по ID.
	GetAll() ([]*domain.Project, error)

	// Update перезаписывает проект с совпадающим ID целиком.
	// Если проект не найден — ошибка, оборачивающая ErrNotFound.
	Update(p *domain.Project) error

	// Delete удаляет проект по ID. Если проект не найден — ошибка,
	// оборачивающая ErrNotFound.
	Delete(id string) error

	// SetActive помечает проект активным (единственный активный проект
	// определяет контекст работы по умолчанию).
	SetActive(id string) error
}

// JSONProjectStore — потокобезопасное хранилище проектов в одном JSON-файле:
//
//	<dir>/projects.json
//
// Все мутации выполняются под эксклюзивной блокировкой, чтения — под
// разделяемой. Запись идёт через временный файл с атомарным переименованием,
// чтобы параллельный читатель никогда не видел обрезанный JSON.
type JSONProjectStore struct {
	mu   sync.RWMutex
	path string
}

var _ ProjectStore = (*JSONProjectStore)(nil)

// NewJSONProjectStore создаёт хранилище проектов в папке dir (пусто → .workplace).
func NewJSONProjectStore(dir string) *JSONProjectStore {
	if dir == "" {
		dir = DefaultDir
	}
	return &JSONProjectStore{path: filepath.Join(dir, ProjectsFile)}
}

// Path возвращает путь к JSON-файлу хранилища.
func (s *JSONProjectStore) Path() string { return s.path }

// Create добавляет новый проект. При пустом CreatedAt проставляет текущее время.
func (s *JSONProjectStore) Create(p *domain.Project) error {
	if err := p.Validate(); err != nil {
		return err
	}
	if p.CreatedAt.IsZero() {
		p.CreatedAt = time.Now().UTC()
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	projects, err := s.loadLocked()
	if err != nil {
		return err
	}
	for _, existing := range projects {
		if existing.ID == p.ID {
			return fmt.Errorf("%w: %s", ErrProjectExists, p.ID)
		}
	}
	projects = append(projects, cloneProject(p))
	return s.saveLocked(projects)
}

// GetAll возвращает все проекты, отсортированные по ID.
// Отсутствующий файл означает пустое хранилище.
func (s *JSONProjectStore) GetAll() ([]*domain.Project, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	projects, err := s.loadLocked()
	if err != nil {
		return nil, err
	}
	sort.Slice(projects, func(i, j int) bool { return projects[i].ID < projects[j].ID })
	return projects, nil
}

// Update перезаписывает проект с совпадающим ID целиком.
func (s *JSONProjectStore) Update(p *domain.Project) error {
	if err := p.Validate(); err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	projects, err := s.loadLocked()
	if err != nil {
		return err
	}
	for i, existing := range projects {
		if existing.ID == p.ID {
			updated := cloneProject(p)
			if updated.CreatedAt.IsZero() {
				updated.CreatedAt = existing.CreatedAt
			}
			projects[i] = updated
			return s.saveLocked(projects)
		}
	}
	return fmt.Errorf("%w: %s", ErrNotFound, p.ID)
}

// Delete удаляет проект по ID.
func (s *JSONProjectStore) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	projects, err := s.loadLocked()
	if err != nil {
		return err
	}
	for i, existing := range projects {
		if existing.ID == id {
			projects = append(projects[:i], projects[i+1:]...)
			return s.saveLocked(projects)
		}
	}
	return fmt.Errorf("%w: %s", ErrNotFound, id)
}

// SetActive помечает проект активным.
func (s *JSONProjectStore) SetActive(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	projects, err := s.loadLocked()
	if err != nil {
		return err
	}
	for _, existing := range projects {
		if existing.ID == id {
			existing.IsActive = true
			return s.saveLocked(projects)
		}
	}
	return fmt.Errorf("%w: %s", ErrNotFound, id)
}

// --- helpers ---------------------------------------------------------------

// loadLocked читает список проектов из файла. Вызывается под блокировкой.
// Отсутствующий или пустой файл — пустое хранилище без ошибки.
func (s *JSONProjectStore) loadLocked() ([]*domain.Project, error) {
	data, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("storage: чтение файла %q: %w", s.path, err)
	}
	if len(data) == 0 {
		return nil, nil
	}
	var projects []*domain.Project
	if err := json.Unmarshal(data, &projects); err != nil {
		return nil, fmt.Errorf("storage: парсинг %q: %w", s.path, err)
	}
	return projects, nil
}

// saveLocked атомарно записывает список проектов в файл. Вызывается под блокировкой.
func (s *JSONProjectStore) saveLocked(projects []*domain.Project) error {
	if projects == nil {
		projects = []*domain.Project{}
	}
	data, err := json.MarshalIndent(projects, "", "  ")
	if err != nil {
		return fmt.Errorf("storage: маршалинг проектов: %w", err)
	}
	data = append(data, '\n')

	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return fmt.Errorf("storage: создание папки %q: %w", filepath.Dir(s.path), err)
	}
	// Через временный файл и переименование: параллельный читатель
	// не должен видеть обрезанный JSON.
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return fmt.Errorf("storage: запись файла %q: %w", s.path, err)
	}
	if err := os.Rename(tmp, s.path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("storage: запись файла %q: %w", s.path, err)
	}
	return nil
}

func cloneProject(p *domain.Project) *domain.Project {
	c := *p
	return &c
}
