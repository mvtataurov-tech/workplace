package storage

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// Подпапки хранилища задач внутри .workplace/.
const (
	FeaturesDir = "features"
	StoriesDir  = "stories"
)

// Имена полей front-matter задач.
const (
	fieldParentID = "parent_id"
	fieldPriority = "priority"
	fieldBranch   = "branch"
	fieldPR       = "pr"
	fieldExtID    = "external_id"
	fieldExtURL   = "external_url"
)

// TaskStore — файловое хранилище фич и историй таск-трекера:
//
//	<dir>/features/<id>.md
//	<dir>/stories/<id>.md
//
// Формат — Markdown + YAML front-matter (id, type, title, parent_id,
// status, priority; у историй ещё branch, pr, external_id и external_url).
type TaskStore struct {
	dir string
}

// NewTaskStore создаёт хранилище задач в папке dir (пусто → .workplace).
func NewTaskStore(dir string) *TaskStore {
	if dir == "" {
		dir = DefaultDir
	}
	return &TaskStore{dir: dir}
}

// Dir возвращает корневую папку хранилища.
func (s *TaskStore) Dir() string { return s.dir }

func (s *TaskStore) path(sub, id string) string {
	return filepath.Join(s.dir, sub, sanitizeID(id)+".md")
}

// SaveFeature сохраняет фичу.
func (s *TaskStore) SaveFeature(f *domain.Feature) error {
	if err := f.Validate(); err != nil {
		return err
	}
	status, prio := f.Status, f.Priority
	if status == "" {
		status = domain.TaskDraft
	}
	if prio == "" {
		prio = domain.PriorityMedium
	}
	data := marshalTask([][2]string{
		{fieldID, f.ID},
		{fieldType, "feature"},
		{fieldTitle, f.Title},
		{fieldParentID, f.ParentID},
		{fieldStatus, string(status)},
		{fieldPriority, string(prio)},
	}, f.Content)
	return writeTask(s.path(FeaturesDir, f.ID), data)
}

// SaveStory сохраняет историю.
func (s *TaskStore) SaveStory(st *domain.Story) error {
	if err := st.Validate(); err != nil {
		return err
	}
	status, prio := st.Status, st.Priority
	if status == "" {
		status = domain.TaskDraft
	}
	if prio == "" {
		prio = domain.PriorityMedium
	}
	fields := [][2]string{
		{fieldID, st.ID},
		{fieldType, "story"},
		{fieldTitle, st.Title},
		{fieldParentID, st.ParentID},
		{fieldStatus, string(status)},
		{fieldPriority, string(prio)},
	}
	if st.Branch != "" {
		fields = append(fields, [2]string{fieldBranch, st.Branch})
	}
	if st.PRNumber > 0 {
		fields = append(fields, [2]string{fieldPR, strconv.Itoa(st.PRNumber)})
	}
	if st.ExternalID != "" {
		fields = append(fields, [2]string{fieldExtID, st.ExternalID})
	}
	if st.ExternalURL != "" {
		fields = append(fields, [2]string{fieldExtURL, st.ExternalURL})
	}
	return writeTask(s.path(StoriesDir, st.ID), marshalTask(fields, st.Content))
}

// LoadFeature загружает фичу (ErrNotFound, если нет).
func (s *TaskStore) LoadFeature(id string) (*domain.Feature, error) {
	fields, content, err := readTask(s.path(FeaturesDir, id), id)
	if err != nil {
		return nil, err
	}
	f := &domain.Feature{
		ID:       fields[fieldID],
		ParentID: fields[fieldParentID],
		Title:    fields[fieldTitle],
		Status:   domain.TaskStatus(fields[fieldStatus]),
		Priority: domain.Priority(fields[fieldPriority]),
		Content:  content,
	}
	if err := f.Validate(); err != nil {
		return nil, err
	}
	return f, nil
}

// LoadStory загружает историю (ErrNotFound, если нет).
func (s *TaskStore) LoadStory(id string) (*domain.Story, error) {
	fields, content, err := readTask(s.path(StoriesDir, id), id)
	if err != nil {
		return nil, err
	}
	st := &domain.Story{
		ID:       fields[fieldID],
		ParentID: fields[fieldParentID],
		Title:    fields[fieldTitle],
		Status:   domain.TaskStatus(fields[fieldStatus]),
		Priority: domain.Priority(fields[fieldPriority]),
		Branch:   fields[fieldBranch],
		Content:  content,

		ExternalID:  fields[fieldExtID],
		ExternalURL: fields[fieldExtURL],
	}
	if v := fields[fieldPR]; v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return nil, fmt.Errorf("storage: история %q: неверный pr %q", id, v)
		}
		st.PRNumber = n
	}
	if err := st.Validate(); err != nil {
		return nil, err
	}
	return st, nil
}

// ListFeatures возвращает все фичи, отсортированные по ID.
func (s *TaskStore) ListFeatures() ([]*domain.Feature, error) {
	ids, err := listIDs(filepath.Join(s.dir, FeaturesDir))
	if err != nil {
		return nil, err
	}
	var out []*domain.Feature
	for _, id := range ids {
		f, err := s.LoadFeature(id)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, nil
}

// ListStories возвращает все истории, отсортированные по ID.
func (s *TaskStore) ListStories() ([]*domain.Story, error) {
	ids, err := listIDs(filepath.Join(s.dir, StoriesDir))
	if err != nil {
		return nil, err
	}
	var out []*domain.Story
	for _, id := range ids {
		st, err := s.LoadStory(id)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, nil
}

// --- helpers ---------------------------------------------------------------

func marshalTask(fields [][2]string, content string) []byte {
	var b strings.Builder
	b.WriteString(frontMatterDelim + "\n")
	for _, kv := range fields {
		fmt.Fprintf(&b, "%s: %s\n", kv[0], kv[1])
	}
	b.WriteString(frontMatterDelim + "\n")
	if strings.TrimSpace(content) != "" {
		b.WriteString("\n" + strings.TrimLeft(content, "\n"))
	}
	return []byte(b.String())
}

func writeTask(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("storage: создание папки %q: %w", filepath.Dir(path), err)
	}
	// Через временный файл и переименование: фоновая отправка статуса в Jira
	// читает историю параллельно с записью и не должна видеть обрезанный файл.
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return fmt.Errorf("storage: запись файла %q: %w", path, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("storage: запись файла %q: %w", path, err)
	}
	return nil
}

func readTask(path, id string) (map[string]string, string, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	if err != nil {
		return nil, "", fmt.Errorf("storage: чтение файла %q: %w", path, err)
	}
	fields, content, err := parseFrontMatter(data)
	if err != nil {
		return nil, "", fmt.Errorf("storage: парсинг %q: %w", path, err)
	}
	return fields, content, nil
}

func listIDs(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("storage: чтение папки %q: %w", dir, err)
	}
	var ids []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".md") {
			ids = append(ids, strings.TrimSuffix(e.Name(), ".md"))
		}
	}
	sort.Strings(ids)
	return ids, nil
}
