// AGENT-SEC-06: аудит и логирование операций агента.
//
// Каждый вызов инструмента пишется в .workplace/logs/agent-audit.log одной
// JSON-строкой (append-only, права 0600). Аргументы и результат маскируются
// через llm.RedactSecrets. Ротация: при превышении maxSize (по умолчанию 100 МБ)
// файл переименовывается в архив с timestamp-суффиксом.
package agent

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// DefaultAuditMaxSize — максимальный размер аудит-лога до ротации: 100 МБ.
const DefaultAuditMaxSize int64 = 100 * 1024 * 1024

// AuditEntry — запись аудит-лога об одном вызове инструмента.
type AuditEntry struct {
	Timestamp  time.Time      `json:"timestamp"`
	SessionID  string         `json:"session_id,omitempty"`
	Iteration  int            `json:"iteration,omitempty"`
	ToolName   string         `json:"tool_name"`
	Args       map[string]any `json:"args,omitempty"` // с маскировкой секретов
	Risk       OperationRisk  `json:"risk"`
	Approved   bool           `json:"approved"`
	ApprovedBy string         `json:"approved_by,omitempty"` // "auto" или "user"
	Duration   time.Duration  `json:"-"`                     // см. MarshalJSON → duration_ms
	Result     string         `json:"result,omitempty"`      // успех/ошибка (маскируется)
}

// auditEntryAlias — представление записи для JSON: Duration → duration_ms.
type auditEntryAlias struct {
	Timestamp  time.Time      `json:"timestamp"`
	SessionID  string         `json:"session_id,omitempty"`
	Iteration  int            `json:"iteration,omitempty"`
	ToolName   string         `json:"tool_name"`
	Args       map[string]any `json:"args,omitempty"`
	Risk       OperationRisk  `json:"risk"`
	Approved   bool           `json:"approved"`
	ApprovedBy string         `json:"approved_by,omitempty"`
	DurationMS int64          `json:"duration_ms"`
	Result     string         `json:"result,omitempty"`
}

// MarshalJSON сериализует запись; длительность — в миллисекундах.
func (e AuditEntry) MarshalJSON() ([]byte, error) {
	return json.Marshal(auditEntryAlias{
		Timestamp:  e.Timestamp,
		SessionID:  e.SessionID,
		Iteration:  e.Iteration,
		ToolName:   e.ToolName,
		Args:       e.Args,
		Risk:       e.Risk,
		Approved:   e.Approved,
		ApprovedBy: e.ApprovedBy,
		DurationMS: e.Duration.Milliseconds(),
		Result:     e.Result,
	})
}

// AuditLogger — append-only JSON-журнал операций агента с ротацией.
type AuditLogger struct {
	mu      sync.Mutex
	path    string
	maxSize int64
	f       *os.File
	size    int64
}

// NewAuditLogger открывает (или создаёт) аудит-лог с лимитом DefaultAuditMaxSize.
// Каталог создаётся при необходимости; права файла — 0600.
func NewAuditLogger(path string) (*AuditLogger, error) {
	return NewAuditLoggerWithLimit(path, DefaultAuditMaxSize)
}

// NewAuditLoggerWithLimit открывает аудит-лог с настраиваемым лимитом размера
// (в тестах используется маленький лимит вместо 100 МБ).
func NewAuditLoggerWithLimit(path string, maxSize int64) (*AuditLogger, error) {
	if path == "" {
		return nil, fmt.Errorf("agent: audit: пустой путь")
	}
	if maxSize <= 0 {
		maxSize = DefaultAuditMaxSize
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("agent: audit: создание каталога %s: %w", dir, err)
	}
	f, size, err := openAuditFile(path)
	if err != nil {
		return nil, err
	}
	return &AuditLogger{path: path, maxSize: maxSize, f: f, size: size}, nil
}

// openAuditFile открывает файл append-only с правами 0600 и возвращает его размер.
func openAuditFile(path string) (*os.File, int64, error) {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, 0, fmt.Errorf("agent: audit: открытие %s: %w", path, err)
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, 0, fmt.Errorf("agent: audit: stat %s: %w", path, err)
	}
	return f, st.Size(), nil
}

// Path — путь активного аудит-лога.
func (l *AuditLogger) Path() string { return l.path }

// Log добавляет запись в журнал. Аргументы и результат маскируются через
// llm.RedactSecrets; перед записью проверяется лимит размера — при превышении
// активный файл архивируется (rotate).
func (l *AuditLogger) Log(entry AuditEntry) error {
	if entry.Timestamp.IsZero() {
		entry.Timestamp = time.Now().UTC()
	}
	entry.Args = maskAuditArgs(entry.Args)
	entry.Result = llm.RedactSecrets(entry.Result)

	line, err := json.Marshal(entry)
	if err != nil {
		return fmt.Errorf("agent: audit: сериализация записи: %w", err)
	}
	line = append(line, '\n')

	l.mu.Lock()
	defer l.mu.Unlock()

	// Ротация до записи: новая строка не должна переполнять лимит.
	if l.size > 0 && l.size+int64(len(line)) > l.maxSize {
		if err := l.rotateLocked(); err != nil {
			return err
		}
	}
	n, err := l.f.Write(line)
	l.size += int64(n)
	if err != nil {
		return fmt.Errorf("agent: audit: запись %s: %w", l.path, err)
	}
	return nil
}

// maskAuditArgs маскирует секреты в аргументах инструмента: сериализация →
// RedactSecrets → обратный разбор. При сбое round-trip возвращаются исходные
// аргументы (маскировка всего текста применится на уровне Result).
func maskAuditArgs(args map[string]any) map[string]any {
	if args == nil {
		return nil
	}
	b, err := json.Marshal(args)
	if err != nil {
		return args
	}
	redacted := llm.RedactSecrets(string(b))
	var out map[string]any
	if err := json.Unmarshal([]byte(redacted), &out); err != nil {
		return args
	}
	return out
}

// rotateLocked архивирует активный лог в файл с timestamp-суффиксом и открывает
// новый. Вызывается под mu.
func (l *AuditLogger) rotateLocked() error {
	archive := fmt.Sprintf("%s.%s", l.path, time.Now().UTC().Format("20060102-150405.000"))
	if err := l.f.Close(); err != nil {
		return fmt.Errorf("agent: audit: закрытие %s перед ротацией: %w", l.path, err)
	}
	if err := os.Rename(l.path, archive); err != nil {
		return fmt.Errorf("agent: audit: архивация %s → %s: %w", l.path, archive, err)
	}
	f, size, err := openAuditFile(l.path)
	if err != nil {
		return err
	}
	l.f = f
	l.size = size
	return nil
}

// Size — текущий размер активного лога в байтах.
func (l *AuditLogger) Size() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.size
}

// Close закрывает активный файл журнала.
func (l *AuditLogger) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	err := l.f.Close()
	if err != nil {
		return fmt.Errorf("agent: audit: закрытие %s: %w", l.path, err)
	}
	return nil
}
