// Package sqlite — хранилище метаданных задач таск-трекера во встроенной
// SQLite-БД (.workplace/tasks.db) на драйвере modernc.org/sqlite (чистый Go,
// без CGO).
//
// В БД хранятся только метаданные узлов дерева Epic -> Feature -> Story
// (id, связи, статусы, приоритеты, ветки). Полное описание задачи остаётся
// в Markdown-файлах .workplace/features/<id>.md и .workplace/stories/<id>.md,
// а SQLite отвечает за быстрый поиск, фильтры и построение дерева.
//
// Конкурентный доступ обеспечивается режимом WAL (параллельные читатели)
// и busy_timeout (переживание гонки писателей) — в отличие от файловых .md
// с поштучным переименованием.
//
// Файлы пакета:
//   - store.go     — подключение БД, схема, CRUD над TaskMeta;
//   - task_store.go — реализация интерфейса app.taskStorer (доменные
//     domain.Feature/domain.Story), context-методы и GetTaskTree.
package sqlite

import (
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/mvtataurov-tech/workplace/internal/domain"

	_ "modernc.org/sqlite" // pure-Go драйвер database/sql
)

// schemaSQL — DDL таблицы tasks и индексов (embed, чтобы не тянуть
// go:generate или строковые константы).
//
//go:embed schema.sql
var schemaSQL string

const (
	// DefaultDir — папка БД по умолчанию внутри проекта.
	DefaultDir = ".workplace"
	// DBFileName — имя файла базы данных.
	DBFileName = "tasks.db"
	// DefaultEpicID / DefaultEpicTitle — корень дерева, пока эпик не задан
	// явно через SetEpic (зеркалит app.DefaultEpicID).
	DefaultEpicID    = "epic_001"
	DefaultEpicTitle = "Epic"
	// timeFormat — формат меток времени (совместим с DATETIME SQLite).
	timeFormat = "2006-01-02 15:04:05"
)

// TaskType — тип узла дерева задач.
type TaskType string

const (
	TaskEpic    TaskType = "epic"
	TaskFeature TaskType = "feature"
	TaskStory   TaskType = "story"
)

// ErrNotFound — задача с таким id отсутствует в БД. Обёрнута над
// sql.ErrNoRows, поэтому errors.Is совпадает и с ErrNotFound, и с
// sql.ErrNoRows (вызывающий код может проверять любую из двух).
var ErrNotFound = fmt.Errorf("sqlite storage: задача не найдена: %w", sql.ErrNoRows)

// TaskMeta — метаданные одного узла дерева задач (строка таблицы tasks).
type TaskMeta struct {
	ID        string
	Type      TaskType
	ParentID  string // "" для эпиков (корней)
	Title     string
	Status    domain.TaskStatus
	Priority  domain.Priority
	Branch    string // пусто — ветки нет
	PRURL     string // пусто — PR ещё не создан
	CreatedAt time.Time
	UpdatedAt time.Time
}

// SQLiteTaskStore — хранилище метаданных задач в SQLite.
// safe для конкурентного использования (database/sql + WAL).
type SQLiteTaskStore struct {
	db   *sql.DB
	path string // путь к файлу tasks.db

	epicID    string // корень дерева (SetEpic)
	epicTitle string

	migrateOnce sync.Once // ленивая миграция доп. колонок (task_store.go)
	migrateErr  error
}

// New открывает (или создаёт) БД в папке dir и инициализирует схему.
// Пустой dir → DefaultDir (.workplace).
func New(dir string) (*SQLiteTaskStore, error) {
	if dir == "" {
		dir = DefaultDir
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("sqlite storage: создание папки %q: %w", dir, err)
	}
	path := filepath.Join(dir, DBFileName)

	// _pragma применяется к каждому соединению пула:
	//   busy_timeout(5000) — ждать 5 c вместо мгновенного SQLITE_BUSY,
	//   journal_mode(WAL)  — читатели не блокируют писателей и наоборот,
	//   foreign_keys(1)    — по умолчанию выключен в SQLite, включаем явно.
	dsn := fmt.Sprintf(
		"file:%s?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)",
		path,
	)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("sqlite storage: открытие %q: %w", path, err)
	}
	// Ping проверяет, что драйвер действительно modernc.org/sqlite
	// и файл доступен на запись.
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("sqlite storage: ping %q: %w", path, err)
	}
	s := &SQLiteTaskStore{
		db:        db,
		path:      path,
		epicID:    DefaultEpicID,
		epicTitle: DefaultEpicTitle,
	}
	if err := InitSchema(db); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// NewInMemory открывает БД в памяти (для тестов).
func NewInMemory() (*SQLiteTaskStore, error) {
	db, err := sql.Open("sqlite", "file::memory:?cache=shared&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, fmt.Errorf("sqlite storage: in-memory open: %w", err)
	}
	s := &SQLiteTaskStore{
		db:        db,
		path:      ":memory:",
		epicID:    DefaultEpicID,
		epicTitle: DefaultEpicTitle,
	}
	if err := InitSchema(db); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// InitSchema создаёт таблицу tasks и индексы (идемпотентно: IF NOT EXISTS).
// Вынесена отдельно, чтобы её можно было вызвать и для миграции
// существующего файла БД.
func InitSchema(db *sql.DB) error {
	if _, err := db.Exec(schemaSQL); err != nil {
		return fmt.Errorf("sqlite storage: init schema: %w", err)
	}
	return nil
}

// Path возвращает путь к файлу БД.
func (s *SQLiteTaskStore) Path() string { return s.path }

// Close закрывает пул соединений.
func (s *SQLiteTaskStore) Close() error { return s.db.Close() }

// SetEpic задаёт корень дерева задач (используется GetTaskTree).
// Пустые значения не затирают текущие.
func (s *SQLiteTaskStore) SetEpic(id, title string) {
	if id != "" {
		s.epicID = id
	}
	if title != "" {
		s.epicTitle = title
	}
}

// EpicID возвращает ID корня дерева.
func (s *SQLiteTaskStore) EpicID() string { return s.epicID }

// --- запись ----------------------------------------------------------------

const upsertSQL = `
INSERT INTO tasks (id, type, parent_id, title, status, priority, branch, pr_url,
                   created_at, updated_at)
VALUES (?, ?, NULLIF(?, ''), ?, ?, ?, NULLIF(?, ''), NULLIF(?, ''), ?, ?)
ON CONFLICT(id) DO UPDATE SET
    type      = excluded.type,
    parent_id = excluded.parent_id,
    title     = excluded.title,
    status    = excluded.status,
    priority  = excluded.priority,
    branch    = excluded.branch,
    pr_url    = excluded.pr_url,
    updated_at = excluded.updated_at`

// Upsert вставляет задачу или обновляет существующую по id.
// created_at сохраняется при обновлении, updated_at проставляется автоматически.
func (s *SQLiteTaskStore) Upsert(t *TaskMeta) error {
	if t.ID == "" {
		return errors.New("sqlite storage: upsert: пустой ID")
	}
	now := time.Now().UTC().Format(timeFormat)
	createdAt, updatedAt := now, now
	if !t.CreatedAt.IsZero() {
		createdAt = t.CreatedAt.UTC().Format(timeFormat)
	}
	if !t.UpdatedAt.IsZero() {
		updatedAt = t.UpdatedAt.UTC().Format(timeFormat)
	}
	status, prio := t.Status, domain.Priority(t.Priority)
	if status == "" {
		status = domain.TaskDraft
	}
	if prio == "" {
		prio = domain.PriorityMedium
	}
	_, err := s.db.Exec(upsertSQL,
		t.ID, string(t.Type), t.ParentID, t.Title,
		string(status), string(prio), t.Branch, t.PRURL,
		createdAt, updatedAt,
	)
	if err != nil {
		return fmt.Errorf("sqlite storage: upsert %q: %w", t.ID, err)
	}
	t.CreatedAt = parseTime(createdAt)
	t.UpdatedAt = parseTime(updatedAt)
	return nil
}

// DeleteTask удаляет задачу; дочерние узлы удаляются каскадно (FK ON DELETE CASCADE).
func (s *SQLiteTaskStore) DeleteTask(id string) error {
	res, err := s.db.Exec(`DELETE FROM tasks WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("sqlite storage: delete %q: %w", id, err)
	}
	return requireAffected(res, id)
}

// --- чтение ----------------------------------------------------------------

const selectCols = `id, type, parent_id, title, status, priority,
                  branch, pr_url, created_at, updated_at`

// Get загружает задачу по id (ErrNotFound, если нет).
func (s *SQLiteTaskStore) Get(id string) (*TaskMeta, error) {
	row := s.db.QueryRow(`SELECT `+selectCols+` FROM tasks WHERE id = ?`, id)
	t, err := scanTask(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	return t, err
}

// ListByType возвращает задачи указанного типа (использует idx_tasks_type),
// отсортированные по ID.
func (s *SQLiteTaskStore) ListByType(t TaskType) ([]*TaskMeta, error) {
	rows, err := s.db.Query(
		`SELECT `+selectCols+` FROM tasks WHERE type = ? ORDER BY id`, string(t),
	)
	if err != nil {
		return nil, fmt.Errorf("sqlite storage: list by type %q: %w", t, err)
	}
	defer rows.Close()
	return scanTasks(rows)
}

// ListChildren возвращает прямых потомков узла (использует idx_tasks_parent_id).
func (s *SQLiteTaskStore) ListChildren(parentID string) ([]*TaskMeta, error) {
	rows, err := s.db.Query(
		`SELECT `+selectCols+` FROM tasks WHERE parent_id = ? ORDER BY id`, parentID,
	)
	if err != nil {
		return nil, fmt.Errorf("sqlite storage: list children of %q: %w", parentID, err)
	}
	defer rows.Close()
	return scanTasks(rows)
}

// All возвращает все задачи одним запросом — этого достаточно для сборки
// дерева domain.BuildTaskTree без обхода .md-файлов.
func (s *SQLiteTaskStore) All() ([]*TaskMeta, error) {
	rows, err := s.db.Query(`SELECT ` + selectCols + ` FROM tasks ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("sqlite storage: list all: %w", err)
	}
	defer rows.Close()
	return scanTasks(rows)
}

// --- адаптеры domain --------------------------------------------------------

// FeatureMeta превращает доменную фичу в строку метаданных.
func FeatureMeta(f *domain.Feature) *TaskMeta {
	return &TaskMeta{
		ID:       f.ID,
		Type:     TaskFeature,
		ParentID: f.ParentID,
		Title:    f.Title,
		Status:   f.Status,
		Priority: f.Priority,
	}
}

// StoryMeta превращает доменную историю в строку метаданных.
func StoryMeta(st *domain.Story) *TaskMeta {
	return &TaskMeta{
		ID:       st.ID,
		Type:     TaskStory,
		ParentID: st.ParentID,
		Title:    st.Title,
		Status:   st.Status,
		Priority: st.Priority,
		Branch:   st.Branch,
	}
}

// --- helpers ----------------------------------------------------------------

// rowScanner — общий интерфейс для *sql.Row и *sql.Rows.
type rowScanner interface {
	Scan(dest ...any) error
}

func scanTask(row rowScanner) (*TaskMeta, error) {
	var (
		t                       TaskMeta
		typ, status             string
		parentID, branch, prURL sql.NullString
		createdAt, updatedAt    string
	)
	err := row.Scan(
		&t.ID, &typ, &parentID, &t.Title, &status, &t.Priority,
		&branch, &prURL, &createdAt, &updatedAt,
	)
	if err != nil {
		return nil, err
	}
	t.Type = TaskType(typ)
	t.Status = domain.TaskStatus(status)
	t.ParentID = parentID.String
	t.Branch = branch.String
	t.PRURL = prURL.String
	t.CreatedAt = parseTime(createdAt)
	t.UpdatedAt = parseTime(updatedAt)
	return &t, nil
}

func scanTasks(rows *sql.Rows) ([]*TaskMeta, error) {
	var out []*TaskMeta
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, fmt.Errorf("sqlite storage: scan task: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func parseTime(v string) time.Time {
	if ts, err := time.ParseInLocation(timeFormat, v, time.UTC); err == nil {
		return ts
	}
	// Драйвер modernc.org/sqlite нормализует DATETIME-колонки к RFC3339
	// при записи — принимаем оба формата.
	if ts, err := time.Parse(time.RFC3339, v); err == nil {
		return ts
	}
	return time.Time{}
}

func requireAffected(res sql.Result, id string) error {
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("sqlite storage: rows affected %q: %w", id, err)
	}
	if n == 0 {
		return fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	return nil
}
