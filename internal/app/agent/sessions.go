// AGENT-UI-06: сессии и история UI-агента.
//
// Каждый запуск агента сохраняется JSON-файлом в
// .workplace/agent-sessions/{id}.json: задача, статус, число итераций,
// токены, история сообщений и результат. Хранилище используется TUI
// (команда чата «agent history») и веб-API (GET /api/agent/sessions).
package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// Статусы сессии агента (UISession.Status).
const (
	SessionStatusRunning   = "running"
	SessionStatusCompleted = "completed"
	SessionStatusCancelled = "cancelled"
	SessionStatusFailed    = "failed"
)

// SessionsDir — каталог сессий агента относительно корня проекта.
const SessionsDir = ".workplace/agent-sessions"

// SessionResult — компактный итог сессии (для истории и API).
type SessionResult struct {
	FinalAnswer  string   `json:"final_answer,omitempty"`
	FilesChanged []string `json:"files_changed,omitempty"`
	Iterations   int      `json:"iterations"`
	TokensUsed   int      `json:"tokens_used"`
	DurationMS   int64    `json:"duration_ms"`
}

// UISession — полная запись сессии агента для сохранения на диск (AGENT-UI-06).
type UISession struct {
	ID          string         `json:"id"`
	Task        string         `json:"task"`
	StartedAt   time.Time      `json:"started_at"`
	CompletedAt *time.Time     `json:"completed_at,omitempty"`
	Status      string         `json:"status"` // running|completed|cancelled|failed
	Iterations  int            `json:"iterations"`
	TokensUsed  int            `json:"tokens_used"`
	Messages    []llm.Message  `json:"messages,omitempty"`
	Result      *SessionResult `json:"result,omitempty"`
}

// SessionStore — файловое хранилище сессий агента: одна сессия на файл
// {id}.json. Потокобезопасен настолько, насколько атомарны операции ФС.
type SessionStore struct {
	dir string
}

// NewSessionStore создаёт хранилище сессий в <workDir>/.workplace/agent-sessions.
func NewSessionStore(workDir string) *SessionStore {
	return &SessionStore{dir: filepath.Join(workDir, SessionsDir)}
}

// Dir — каталог сессий.
func (s *SessionStore) Dir() string { return s.dir }

// sessionFileName валидирует ID сессии и возвращает имя файла.
// Hex-строка 8..64 символов — защита от path traversal («../», «/»).
func sessionFileName(id string) (string, error) {
	if len(id) < 8 || len(id) > 64 {
		return "", fmt.Errorf("agent: некорректный ID сессии %q", id)
	}
	for _, c := range []byte(strings.ToLower(id)) {
		switch {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'f':
		default:
			return "", fmt.Errorf("agent: некорректный ID сессии %q", id)
		}
	}
	return id + ".json", nil
}

// Save записывает сессию в {id}.json (каталог создаётся при необходимости).
func (s *SessionStore) Save(sess *UISession) error {
	if sess == nil || strings.TrimSpace(sess.ID) == "" {
		return fmt.Errorf("agent: сохранение сессии: пустой ID")
	}
	name, err := sessionFileName(sess.ID)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return fmt.Errorf("agent: создание каталога сессий %s: %w", s.dir, err)
	}
	data, err := json.MarshalIndent(sess, "", "  ")
	if err != nil {
		return fmt.Errorf("agent: сериализация сессии %s: %w", sess.ID, err)
	}
	if err := os.WriteFile(filepath.Join(s.dir, name), data, 0o644); err != nil {
		return fmt.Errorf("agent: запись сессии %s: %w", sess.ID, err)
	}
	return nil
}

// Get загружает сессию по ID.
func (s *SessionStore) Get(id string) (*UISession, error) {
	name, err := sessionFileName(id)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(filepath.Join(s.dir, name))
	if err != nil {
		return nil, fmt.Errorf("agent: чтение сессии %s: %w", id, err)
	}
	var sess UISession
	if err := json.Unmarshal(data, &sess); err != nil {
		return nil, fmt.Errorf("agent: разбор сессии %s: %w", id, err)
	}
	return &sess, nil
}

// List возвращает сессии, отсортированные по времени запуска (новые сверху).
// limit <= 0 — все. Битые файлы пропускаются.
func (s *SessionStore) List(limit int) ([]*UISession, error) {
	entries, err := os.ReadDir(s.dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("agent: чтение каталога сессий %s: %w", s.dir, err)
	}
	out := make([]*UISession, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(s.dir, e.Name()))
		if err != nil {
			continue
		}
		var sess UISession
		if json.Unmarshal(data, &sess) != nil || sess.ID == "" {
			continue // битый файл — пропускаем
		}
		out = append(out, &sess)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].StartedAt.After(out[j].StartedAt) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}
