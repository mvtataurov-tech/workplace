package memory

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// MemoryEntry — запись долгосрочной памяти (AGENT-MEM-02).
type MemoryEntry struct {
	Key       string         `json:"key"`
	Content   string         `json:"content"`
	Metadata  map[string]any `json:"metadata,omitempty"`
	Score     float64        `json:"score,omitempty"` // релевантность для векторного/текстового поиска
	CreatedAt time.Time      `json:"created_at"`
}

// LongTermMemory — интерфейс долгосрочной памяти между сессиями.
// Реализации: FileBasedMemory (заметки на диске) и VectorMemory (векторное
// хранилище через HTTP).
type LongTermMemory interface {
	// Store сохраняет запись; существующий ключ перезаписывается.
	Store(key string, content string, metadata map[string]any) error
	// Search возвращает релевантные записи (Score > 0), отсортированные по
	// убыванию релевантности; limit <= 0 — без ограничения.
	Search(query string, limit int) ([]MemoryEntry, error)
	// Delete удаляет запись по ключу.
	Delete(key string) error
	// List возвращает все записи (недавние первыми).
	List() ([]MemoryEntry, error)
}

var (
	// ErrMemoryNotFound — запись с таким ключом отсутствует.
	ErrMemoryNotFound = errors.New("memory: запись не найдена")
	// ErrEmptyKey — пустой ключ записи.
	ErrEmptyKey = errors.New("memory: пустой ключ записи")
)

// --- FileBasedMemory -----------------------------------------------------------

// FileBasedMemory — долгосрочная память в виде JSON-файлов в каталоге
// .workplace/agent-memory/ (AGENT-MEM-02a). Имя файла — хэш ключа, поэтому
// ключи могут содержать любые символы. Поиск — по токенам запроса против
// ключа, контента и метаданных; при превышении MaxEntries удаляются самые
// старые записи.
//
// Потокобезопасна (Mutex): операции выполняются агентом из горутин цикла
// и инструментов.
type FileBasedMemory struct {
	dir        string
	mu         sync.Mutex
	maxEntries int
}

var _ LongTermMemory = (*FileBasedMemory)(nil)

// NewFileBasedMemory создаёт файловую память; пустой dir → DefaultLongTermPath,
// maxEntries <= 0 → DefaultMaxEntries. Каталог создаётся при вызове.
func NewFileBasedMemory(dir string, maxEntries int) (*FileBasedMemory, error) {
	if strings.TrimSpace(dir) == "" {
		dir = DefaultLongTermPath
	}
	if maxEntries <= 0 {
		maxEntries = DefaultMaxEntries
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("memory: создание каталога %s: %w", dir, err)
	}
	return &FileBasedMemory{dir: dir, maxEntries: maxEntries}, nil
}

// entryFileName — имя файла записи по ключу (sha256-хэш, 16 hex-символов).
func entryFileName(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:8]) + ".json"
}

// Store сохраняет запись (перезаписывая запись с тем же ключом) и вытесняет
// самые старые записи при превышении MaxEntries.
func (m *FileBasedMemory) Store(key string, content string, metadata map[string]any) error {
	if strings.TrimSpace(key) == "" {
		return fmt.Errorf("%w: store", ErrEmptyKey)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	entry := MemoryEntry{
		Key:       key,
		Content:   content,
		Metadata:  metadata,
		CreatedAt: time.Now().UTC(),
	}
	data, err := json.MarshalIndent(entry, "", "  ")
	if err != nil {
		return fmt.Errorf("memory: сериализация записи %q: %w", key, err)
	}
	path := filepath.Join(m.dir, entryFileName(key))
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return fmt.Errorf("memory: запись %q: %w", key, err)
	}
	return m.evictLocked()
}

// Search возвращает записи с хотя бы одним совпадением токена запроса,
// отсортированные по убыванию Score (при равенстве — по свежести).
func (m *FileBasedMemory) Search(query string, limit int) ([]MemoryEntry, error) {
	qTokens := strings.Fields(strings.ToLower(query))

	entries, err := m.loadAllLocked()
	if err != nil {
		return nil, err
	}

	var out []MemoryEntry
	for _, e := range entries {
		score := scoreEntry(e, qTokens)
		if score > 0 {
			e.Score = score
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// Delete удаляет запись по ключу; отсутствующий ключ → ErrMemoryNotFound.
func (m *FileBasedMemory) Delete(key string) error {
	if strings.TrimSpace(key) == "" {
		return fmt.Errorf("%w: delete", ErrEmptyKey)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	path := filepath.Join(m.dir, entryFileName(key))
	if err := os.Remove(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w: %q", ErrMemoryNotFound, key)
		}
		return fmt.Errorf("memory: удаление %q: %w", key, err)
	}
	return nil
}

// List возвращает все записи, недавние первыми.
func (m *FileBasedMemory) List() ([]MemoryEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	entries, err := m.loadAllLocked()
	if err != nil {
		return nil, err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].CreatedAt.After(entries[j].CreatedAt) })
	return entries, nil
}

// loadAllLocked читает все записи из каталога; повреждённые файлы пропускаются.
func (m *FileBasedMemory) loadAllLocked() ([]MemoryEntry, error) {
	dirEntries, err := os.ReadDir(m.dir)
	if err != nil {
		return nil, fmt.Errorf("memory: чтение каталога %s: %w", m.dir, err)
	}
	var out []MemoryEntry
	for _, de := range dirEntries {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".json") {
			continue
		}
		data, rerr := os.ReadFile(filepath.Join(m.dir, de.Name()))
		if rerr != nil {
			continue
		}
		var e MemoryEntry
		if jerr := json.Unmarshal(data, &e); jerr != nil || strings.TrimSpace(e.Key) == "" {
			continue
		}
		out = append(out, e)
	}
	return out, nil
}

// evictLocked удаляет самые старые записи при превышении MaxEntries.
func (m *FileBasedMemory) evictLocked() error {
	entries, err := m.loadAllLocked()
	if err != nil {
		return err
	}
	if len(entries) <= m.maxEntries {
		return nil
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].CreatedAt.Equal(entries[j].CreatedAt) {
			return entries[i].Key < entries[j].Key
		}
		return entries[i].CreatedAt.Before(entries[j].CreatedAt)
	})
	for _, e := range entries[:len(entries)-m.maxEntries] {
		_ = os.Remove(filepath.Join(m.dir, entryFileName(e.Key)))
	}
	return nil
}

// scoreEntry — эвристическая релевантность записи токену запроса [0..1]:
// совпадение с ключом весит 2, с контентом и метаданными — 1.
func scoreEntry(e MemoryEntry, qTokens []string) float64 {
	if len(qTokens) == 0 {
		return 0
	}
	key := strings.ToLower(e.Key)
	content := strings.ToLower(e.Content)
	meta := strings.ToLower(metadataString(e.Metadata))

	matched := 0
	for _, t := range qTokens {
		switch {
		case strings.Contains(key, t):
			matched += 2
		case strings.Contains(content, t):
			matched += 1
		case meta != "" && strings.Contains(meta, t):
			matched += 1
		}
	}
	if matched == 0 {
		return 0
	}
	score := float64(matched) / (float64(len(qTokens)) * 2)
	if score > 1 {
		score = 1
	}
	return score
}

// metadataString — плоское строковое представление метаданных для поиска.
func metadataString(meta map[string]any) string {
	var sb strings.Builder
	for _, v := range meta {
		switch item := v.(type) {
		case string:
			sb.WriteString(item)
			sb.WriteByte(' ')
		case []string:
			sb.WriteString(strings.Join(item, " "))
			sb.WriteByte(' ')
		default:
			if b, err := json.Marshal(v); err == nil {
				sb.Write(b)
				sb.WriteByte(' ')
			}
		}
	}
	return sb.String()
}
