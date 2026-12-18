package storage

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/gofrs/flock"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// DefaultDir — имя папки хранилища по умолчанию.
const DefaultDir = ".workplace"

// FileStore — файловая реализация ArtifactStore.
// Каждый артефакт хранится в отдельном Markdown-файле
// с YAML front-matter: <dir>/<id>.md.
type FileStore struct {
	dir string // папка хранилища (обычно .workplace/)
}

// Проверка реализации интерфейса на этапе компиляции.
var _ ArtifactStore = (*FileStore)(nil)

// NewFileStore создаёт файловое хранилище в указанной папке.
// Если dir пуст — используется DefaultDir (.workplace).
func NewFileStore(dir string) *FileStore {
	if dir == "" {
		dir = DefaultDir
	}
	return &FileStore{dir: dir}
}

// Dir возвращает папку хранилища.
func (s *FileStore) Dir() string {
	return s.dir
}

// path возвращает путь к файлу артефакта по его ID.
func (s *FileStore) path(id string) string {
	return filepath.Join(s.dir, sanitizeID(id)+".md")
}

// lockPath возвращает путь к sidecar-файлу блокировки артефакта.
// Файл лежит во временной директории ОС (ключ — хеш абсолютного пути
// артефакта), а не рядом с .md: иначе .lock-файлы засоряют рабочее дерево git
// проекта (untracked) и могли бы попасть в автокоммиты.
func (s *FileStore) lockPath(id string) string {
	p := s.path(id)
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	sum := sha256.Sum256([]byte(p))
	return filepath.Join(os.TempDir(), "workplace-locks", hex.EncodeToString(sum[:16])+".lock")
}

// sanitizeID защищает от path traversal в идентификаторах:
// разделители путей и точки заменяются на подчёркивания.
func sanitizeID(id string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case '/', '\\', '.':
			return '_'
		}
		return r
	}, id)
}

// Save сохраняет (или перезаписывает) артефакт в Markdown-файл.
// Запись сериализуется эксклюзивной блокировкой flock
// (github.com/gofrs/flock — кроссплатформенно: flock(2) на Unix,
// LockFileEx на Windows): конкурентные Save одного артефакта не
// перемешивают запись и не оставляют полузаписанный файл.
func (s *FileStore) Save(artifact *domain.Artifact) error {
	if artifact == nil {
		return fmt.Errorf("storage: сохранение nil-артефакта")
	}

	// Сериализация (внутри — валидация артефакта).
	data, err := MarshalArtifact(artifact)
	if err != nil {
		return err
	}

	// Создаём папку хранилища при первом сохранении.
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return fmt.Errorf("storage: создание папки %q: %w", s.dir, err)
	}

	// Эксклюзивная блокировка файла артефакта на время записи.
	lockFile := s.lockPath(artifact.ID)
	if err := os.MkdirAll(filepath.Dir(lockFile), 0o755); err != nil {
		return fmt.Errorf("storage: создание папки блокировок: %w", err)
	}
	fl := flock.New(lockFile)
	if err := fl.Lock(); err != nil {
		return fmt.Errorf("storage: блокировка файла %q: %w", s.path(artifact.ID), err)
	}
	defer func() { _ = fl.Unlock() }()

	if err := os.WriteFile(s.path(artifact.ID), data, 0o644); err != nil {
		return fmt.Errorf("storage: запись файла %q: %w", s.path(artifact.ID), err)
	}
	return nil
}

// Load загружает артефакт по идентификатору.
func (s *FileStore) Load(id string) (*domain.Artifact, error) {
	data, err := os.ReadFile(s.path(id))
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	if err != nil {
		return nil, fmt.Errorf("storage: чтение файла %q: %w", s.path(id), err)
	}

	artifact, err := ParseArtifact(data)
	if err != nil {
		return nil, fmt.Errorf("storage: парсинг %q: %w", s.path(id), err)
	}
	return artifact, nil
}

// UpdateStatus изменяет статус артефакта и перезаписывает файл.
func (s *FileStore) UpdateStatus(id string, status domain.Status) error {
	artifact, err := s.Load(id)
	if err != nil {
		return err
	}

	artifact.Status = status

	// Save выполнит валидацию (в том числе допустимость статуса).
	return s.Save(artifact)
}

// ListByStage возвращает все артефакты указанного этапа,
// отсортированные по ID. Пустое хранилище — пустой список.
func (s *FileStore) ListByStage(stage domain.Stage) ([]*domain.Artifact, error) {
	entries, err := os.ReadDir(s.dir)
	if errors.Is(err, os.ErrNotExist) {
		// Хранилище ещё не создавалось — артефактов нет.
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("storage: чтение папки %q: %w", s.dir, err)
	}

	var result []*domain.Artifact

	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
			continue // пропускаем не-Markdown файлы (в т.ч. *.md.lock)
		}

		id := strings.TrimSuffix(entry.Name(), ".md")

		artifact, err := s.Load(id)
		if err != nil {
			return nil, fmt.Errorf("storage: чтение артефакта %q: %w", entry.Name(), err)
		}

		// Фильтруем по этапу через тип артефакта.
		artifactStage, err := domain.StageForType(artifact.Type)
		if err != nil {
			continue // неизвестный тип — пропускаем
		}
		if artifactStage == stage {
			result = append(result, artifact)
		}
	}

	sort.Slice(result, func(i, j int) bool {
		return result[i].ID < result[j].ID
	})
	return result, nil
}
