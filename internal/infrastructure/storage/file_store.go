package storage

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/gofrs/flock"

	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/pkg/metrics"
)

// DefaultDir — имя папки хранилища по умолчанию.
const DefaultDir = ".workplace"

// frontMatterScanLimit — сколько байт головы файла артефакта читать при
// фильтрации по этапу в ListByStage. Front-matter всегда в начале файла
// и занимает сотни байт; 8 KiB с большим запасом покрывают даже артефакты
// с обширной метадатой.
const frontMatterScanLimit = 8 << 10

// FileStore — файловая реализация ArtifactStore.
// Каждый артефакт хранится в отдельном Markdown-файле
// с YAML front-matter: <dir>/<id>.md.
//
// Производительность:
//   - in-memory индекс метаданных (ArtifactIndex): повторные ListByStage
//     отсеивают чужие этапы без чтения файлов, пока артефакт не менялся;
//   - метрики: длительности storage.save/load/list_by_stage/update_statuses
//     и счётчики ошибок пишутся в metrics.Default.
type FileStore struct {
	dir string // папка хранилища (обычно .workplace/)

	index *ArtifactIndex // in-memory индекс этапа/статуса по отпечатку файла
}

// Проверка реализации интерфейса на этапе компиляции.
var _ ArtifactStore = (*FileStore)(nil)

// BatchStatusUpdater — необязательный интерфейс хранилища, умеющего
// обновлять статусы нескольких артефактов за один проход (реализует FileStore).
type BatchStatusUpdater interface {
	UpdateStatuses(updates map[string]domain.Status) error
}

var _ BatchStatusUpdater = (*FileStore)(nil)

// NewFileStore создаёт файловое хранилище в указанной папке.
// Если dir пуст — используется DefaultDir (.workplace).
func NewFileStore(dir string) *FileStore {
	if dir == "" {
		dir = DefaultDir
	}
	return &FileStore{dir: dir, index: newArtifactIndex()}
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
	start := time.Now()
	err := s.save(artifact)
	metrics.ObserveOp("storage.save", time.Since(start))
	if err != nil {
		metrics.IncErrors("storage.save", "write")
	}
	return err
}

// save — тело Save без метрик (внутренние вызовы: UpdateStatus, UpdateStatuses).
func (s *FileStore) save(artifact *domain.Artifact) error {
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

	// Обновляем in-memory индекс: этап известен из артефакта, отпечаток
	// (mtime/size) — со свежего stat. Индекс устаревать не должен.
	if info, err := os.Stat(s.path(artifact.ID)); err == nil {
		stage, _ := domain.StageForType(artifact.Type)
		s.index.put(artifact.ID, artifactMeta{
			stage:   stage,
			status:  artifact.Status,
			modTime: info.ModTime(),
			size:    info.Size(),
		})
	}
	return nil
}

// Load загружает артефакт по идентификатору.
func (s *FileStore) Load(id string) (*domain.Artifact, error) {
	start := time.Now()
	a, err := s.load(id)
	metrics.ObserveOp("storage.load", time.Since(start))
	if err != nil {
		kind := "read"
		if errors.Is(err, ErrNotFound) {
			kind = "not_found"
		}
		metrics.IncErrors("storage.load", kind)
	}
	return a, err
}

// load — тело Load без метрик (внутренние вызовы).
func (s *FileStore) load(id string) (*domain.Artifact, error) {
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
	artifact, err := s.load(id)
	if err != nil {
		return err
	}

	artifact.Status = status

	// save выполнит валидацию (в том числе допустимость статуса).
	return s.save(artifact)
}

// UpdateStatuses обновляет статусы нескольких артефактов за один проход:
// каждый файл читается и перезаписывается один раз, ошибки по отдельным
// ID не прерывают проход и объединяются через errors.Join. Порядок обработки
// детерминирован (ID сортируются). Реализация необязательного интерфейса
// BatchStatusUpdater.
func (s *FileStore) UpdateStatuses(updates map[string]domain.Status) error {
	start := time.Now()
	defer func() { metrics.ObserveOp("storage.update_statuses", time.Since(start)) }()

	ids := make([]string, 0, len(updates))
	for id := range updates {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	var errs []error
	for _, id := range ids {
		artifact, err := s.load(id)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", id, err))
			continue
		}
		artifact.Status = updates[id]
		if err := s.save(artifact); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", id, err))
		}
	}

	err := errors.Join(errs...)
	if err != nil {
		metrics.IncErrors("storage.update_statuses", "write")
	}
	return err
}

// headFrontMatter читает только ГОЛОВУ файла артефакта (до frontMatterScanLimit
// байт) и разбирает YAML front-matter в плоские поля.
//
// Разбор строгий: голова не начинается с «---», front-matter не закрыт
// в пределах лимита, встречается строка не формата key: value — ok == false,
// и вызывающий откатывается на полный Load (битый или необычный файл
// полностью парсится, как раньше).
func (s *FileStore) headFrontMatter(path string) (map[string]string, bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer func() { _ = f.Close() }()

	data, err := io.ReadAll(io.LimitReader(f, frontMatterScanLimit))
	if err != nil {
		return nil, false
	}

	// CRLF → LF (как в parseFrontMatter: git autocrlf, Windows).
	text := strings.ReplaceAll(string(data), "\r\n", "\n")

	prefix := frontMatterDelim + "\n"
	if !strings.HasPrefix(text, prefix) {
		return nil, false // нет front-matter — доверимся полному разбору
	}

	// Закрывающий разделитель ищем в остатке после открывающего «---».
	rest := text[len(prefix):]
	end := strings.Index(rest, "\n"+frontMatterDelim)
	if end < 0 {
		return nil, false // не закрыт в пределах лимита — полный разбор
	}
	fmBlock := rest[:end]

	fields := make(map[string]string, 8)
	for _, line := range strings.Split(fmBlock, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue // пустые строки и комментарии — как в parseFrontMatter
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			// Битый front-matter: строгий разбор уступает место полному,
			// чтобы ошибки такого файла всплывали как раньше.
			return nil, false
		}
		fields[strings.TrimSpace(key)] = unquoteValue(strings.TrimSpace(value))
	}
	return fields, true
}

// headStage читает голову файла и возвращает этап артефакта по полю type.
// Присутствующий, но неизвестный тип — ok == true с пустым этапом: такой
// артефакт не принадлежит ни одному этапу. Нет поля type или битый
// front-matter — ok == false (откат на полный Load).
func (s *FileStore) headStage(path string) (domain.Stage, bool) {
	fields, ok := s.headFrontMatter(path)
	if !ok {
		return "", false
	}
	typeValue, found := fields[fieldType]
	if !found {
		return "", false // без type полный разбор решит, годен ли артефакт
	}
	stage, _ := domain.StageForType(domain.ArtifactType(typeValue))
	return stage, true // неизвестный тип → пустой этап (ни одному не равен)
}

// ListByStage возвращает все артефакты указанного этапа,
// отсортированные по ID. Пустое хранилище — пустой список.
//
// Фильтр по этапу двухуровневый:
//  1. In-memory индекс (ArtifactIndex): если файл не менялся с прошлой
//     индексации, этап известен без чтения — чужие этапы отсеиваются
//     бесплатно.
//  2. Голова файла (headFrontMatter, до frontMatterScanLimit байт): для
//     файлов вне индекса читается только front-matter; определённый чужой
//     этап — файл пропускается без чтения тела и полного парсинга.
//
// Hint не разрешён (битый/необычный файл) или тип совпал — полный Load,
// как и раньше.
func (s *FileStore) ListByStage(stage domain.Stage) ([]*domain.Artifact, error) {
	start := time.Now()
	result, err := s.listByStage(stage)
	metrics.ObserveOp("storage.list_by_stage", time.Since(start))
	if err != nil {
		metrics.IncErrors("storage.list_by_stage", "read")
	}
	return result, err
}

func (s *FileStore) listByStage(stage domain.Stage) ([]*domain.Artifact, error) {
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
		path := s.path(id)

		// 1. Индекс: файл не менялся — этап известен без чтения.
		skip, indexed := false, false
		if info, err := entry.Info(); err == nil {
			if meta, ok := s.index.get(id, info); ok {
				indexed = true
				if meta.stage != stage {
					skip = true
				}
			}
		}

		// 2. Голова файла: разбираем front-matter и пополняем индекс.
		if !indexed && !skip {
			if fields, ok := s.headFrontMatter(path); ok {
				if _, hasType := fields[fieldType]; hasType {
					sStage, _ := domain.StageForType(domain.ArtifactType(fields[fieldType]))
					if info, err := entry.Info(); err == nil {
						s.index.put(id, artifactMeta{
							stage:   sStage,
							status:  domain.Status(fields[fieldStatus]),
							modTime: info.ModTime(),
							size:    info.Size(),
						})
					}
					if sStage != stage {
						skip = true
					}
				}
			}
		}
		if skip {
			continue
		}

		artifact, err := s.load(id)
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
