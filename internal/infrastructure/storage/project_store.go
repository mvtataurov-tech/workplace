package storage

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/pkg/metrics"
)

// ProjectsFileName — имя JSON-файла проектов внутри .workplace/.
const ProjectsFileName = "projects.json"

// ProjectStore — интерфейс хранилища проектов.
// Реализация: FileProjectStore (JSON-файл .workplace/projects.json).
type ProjectStore interface {
	// Create добавляет проект. Пустой ID генерируется из названия;
	// сгенерированный ID записывается в переданную структуру.
	Create(p *domain.Project) error

	// GetAll возвращает все проекты, отсортированные по ID.
	GetAll() ([]*domain.Project, error)

	// GetByID возвращает проект по ID (ErrNotFound, если нет).
	GetByID(id string) (*domain.Project, error)

	// Update заменяет название/путь/описание/режим проекта по его ID.
	// Флаг IsActive не меняется (управляется через SetActive);
	// пустой Mode сохраняет прежний режим.
	Update(p *domain.Project) error

	// Delete удаляет проект по ID (ErrNotFound, если нет).
	Delete(id string) error

	// SetActive делает проект активным, остальные — неактивными
	// (ErrNotFound, если ID не найден).
	SetActive(id string) error
}

// FileProjectStore — потокобезопасное хранилище проектов в одном
// JSON-файле: <dir>/projects.json. Все операции сериализуются mutex'ом;
// запись — через временный файл и переименование (читатель не видит
// обрезанный файл). Операции наблюдаются метриками projects.*.
type FileProjectStore struct {
	mu   sync.Mutex
	path string
}

// Проверка реализации интерфейса на этапе компиляции.
var _ ProjectStore = (*FileProjectStore)(nil)

// NewProjectStore создаёт хранилище проектов в папке dir (пусто → .workplace).
func NewProjectStore(dir string) *FileProjectStore {
	if dir == "" {
		dir = DefaultDir
	}
	return &FileProjectStore{path: filepath.Join(dir, ProjectsFileName)}
}

// Path возвращает путь к JSON-файлу проектов.
func (s *FileProjectStore) Path() string { return s.path }

// Create добавляет проект (см. ProjectStore.Create).
func (s *FileProjectStore) Create(p *domain.Project) error {
	start := time.Now()
	err := s.create(p)
	metrics.ObserveOp("projects.create", time.Since(start))
	if err != nil {
		metrics.IncErrors("projects.create", projectErrKind(err))
	}
	return err
}

func (s *FileProjectStore) create(p *domain.Project) error {
	if p == nil {
		return fmt.Errorf("storage: создание nil-проекта")
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	list, err := s.load()
	if err != nil {
		return err
	}
	if p.ID == "" {
		p.ID = generateProjectID(p.Name, list)
	}
	if p.Mode == "" {
		p.Mode = domain.ModeProduction
	}
	if p.CreatedAt.IsZero() {
		p.CreatedAt = time.Now().UTC()
	}
	if err := p.Validate(); err != nil {
		return err
	}
	for _, ex := range list {
		if ex.ID == p.ID {
			return fmt.Errorf("storage: проект %q уже существует", p.ID)
		}
	}
	cp := *p
	return s.save(append(list, &cp))
}

// GetAll возвращает все проекты, отсортированные по ID.
func (s *FileProjectStore) GetAll() ([]*domain.Project, error) {
	start := time.Now()
	out, err := s.getAll()
	metrics.ObserveOp("projects.get_all", time.Since(start))
	if err != nil {
		metrics.IncErrors("projects.get_all", projectErrKind(err))
	}
	return out, err
}

func (s *FileProjectStore) getAll() ([]*domain.Project, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.load()
}

// GetByID возвращает проект по ID (ErrNotFound, если нет).
func (s *FileProjectStore) GetByID(id string) (*domain.Project, error) {
	start := time.Now()
	p, err := s.getByID(id)
	metrics.ObserveOp("projects.get_by_id", time.Since(start))
	if err != nil {
		metrics.IncErrors("projects.get_by_id", projectErrKind(err))
	}
	return p, err
}

func (s *FileProjectStore) getByID(id string) (*domain.Project, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	list, err := s.load()
	if err != nil {
		return nil, err
	}
	for _, p := range list {
		if p.ID == id {
			return p, nil
		}
	}
	return nil, fmt.Errorf("%w: проект %s", ErrNotFound, id)
}

// Update заменяет название/путь/описание проекта (IsActive сохраняется).
func (s *FileProjectStore) Update(p *domain.Project) error {
	start := time.Now()
	err := s.update(p)
	metrics.ObserveOp("projects.update", time.Since(start))
	if err != nil {
		metrics.IncErrors("projects.update", projectErrKind(err))
	}
	return err
}

func (s *FileProjectStore) update(p *domain.Project) error {
	if p == nil {
		return fmt.Errorf("storage: обновление nil-проекта")
	}
	if err := p.Validate(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	list, err := s.load()
	if err != nil {
		return err
	}
	for i, ex := range list {
		if ex.ID == p.ID {
			cp := *p
			cp.IsActive = ex.IsActive
			if cp.Mode == "" {
				cp.Mode = ex.Mode // режим не задан — сохраняем прежний
			}
			if cp.CreatedAt.IsZero() {
				cp.CreatedAt = ex.CreatedAt
			}
			list[i] = &cp
			return s.save(list)
		}
	}
	return fmt.Errorf("%w: проект %s", ErrNotFound, p.ID)
}

// Delete удаляет проект по ID.
func (s *FileProjectStore) Delete(id string) error {
	start := time.Now()
	err := s.delete(id)
	metrics.ObserveOp("projects.delete", time.Since(start))
	if err != nil {
		metrics.IncErrors("projects.delete", projectErrKind(err))
	}
	return err
}

func (s *FileProjectStore) delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	list, err := s.load()
	if err != nil {
		return err
	}
	for i, p := range list {
		if p.ID == id {
			return s.save(append(list[:i], list[i+1:]...))
		}
	}
	return fmt.Errorf("%w: проект %s", ErrNotFound, id)
}

// SetActive делает проект активным, остальные — неактивными.
func (s *FileProjectStore) SetActive(id string) error {
	start := time.Now()
	err := s.setActive(id)
	metrics.ObserveOp("projects.set_active", time.Since(start))
	if err != nil {
		metrics.IncErrors("projects.set_active", projectErrKind(err))
	}
	return err
}

func (s *FileProjectStore) setActive(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	list, err := s.load()
	if err != nil {
		return err
	}
	found := false
	for _, p := range list {
		if p.ID == id {
			found = true
		}
		p.IsActive = p.ID == id
	}
	if !found {
		return fmt.Errorf("%w: проект %s", ErrNotFound, id)
	}
	return s.save(list)
}

// --- helpers ---------------------------------------------------------------

// load читает файл целиком (отсутствие файла — пустой список).
// Вызывать под s.mu. Возвращает копии записей.
func (s *FileProjectStore) load() ([]*domain.Project, error) {
	data, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("storage: чтение файла %q: %w", s.path, err)
	}
	var list []*domain.Project
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, fmt.Errorf("storage: парсинг %q: %w", s.path, err)
	}
	for _, p := range list {
		if p.Mode == "" {
			p.Mode = domain.ModeProduction // старые проекты без поля mode
		}
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	return list, nil
}

// save записывает список атомарно (tmp + rename). Вызывать под s.mu.
func (s *FileProjectStore) save(list []*domain.Project) error {
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return fmt.Errorf("storage: сериализация проектов: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return fmt.Errorf("storage: создание папки %q: %w", filepath.Dir(s.path), err)
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o644); err != nil {
		return fmt.Errorf("storage: запись файла %q: %w", s.path, err)
	}
	if err := os.Rename(tmp, s.path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("storage: запись файла %q: %w", s.path, err)
	}
	return nil
}

// generateProjectID строит свободный ID из названия: proj_<slug>,
// при коллизии — proj_<slug>_2, _3, … Пустой slug → proj_project.
func generateProjectID(name string, list []*domain.Project) string {
	slug := strings.Map(func(r rune) rune {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			return unicode.ToLower(r)
		default:
			return '_'
		}
	}, name)
	for strings.Contains(slug, "__") {
		slug = strings.ReplaceAll(slug, "__", "_")
	}
	slug = strings.Trim(slug, "_")
	if slug == "" {
		slug = "project"
	}
	base := "proj_" + slug
	taken := make(map[string]bool, len(list))
	for _, p := range list {
		taken[p.ID] = true
	}
	id := base
	for i := 2; taken[id]; i++ {
		id = fmt.Sprintf("%s_%d", base, i)
	}
	return id
}

// projectErrKind — класс ошибки для метрик.
func projectErrKind(err error) string {
	if errors.Is(err, ErrNotFound) {
		return "not_found"
	}
	return "io"
}
