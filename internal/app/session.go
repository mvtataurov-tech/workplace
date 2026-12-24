// SessionManager — состояние веб/TUI-сессии workplace: текущий этап,
// статусы этапов, история чата, активная задача и статус сборки.
// Менеджер одинаково доступен TUI и HTTP-контроллерам (internal/web):
// UI-слой хранит в нём только состояние и не содержит бизнес-логики.
//
// Потокобезопасность: все методы защищены sync.RWMutex; наружу отдаются
// копии (Snapshot/clone), чтобы вызывающая сторона не держала указатель
// на внутреннее состояние.
//
// Persistence (опционально): каждая сессия — JSON-файл в папке
// .workplace/sessions/<id>.json; при создании менеджера с PersistDir
// состояние восстанавливается после перезапуска сервера. Неактивные
// сессии удаляются Cleanup'ом по TTL (по умолчанию 30 минут).
package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

const (
	// DefaultSessionTTL — таймаут неактивности сессии: по истечении
	// сессия считается неактивной и удаляется Cleanup'ом.
	DefaultSessionTTL = 30 * time.Minute

	// SessionsDirName — имя папки снапшотов сессий внутри .workplace/.
	SessionsDirName = "sessions"

	// sessionFileVersion — версия формата файла сессии.
	sessionFileVersion = 1

	// MaxChatMessages — предел длины истории чата в сессии: при превышении
	// отбрасываются самые старые сообщения (как в web.trimHistory).
	MaxChatMessages = 200
)

// Статусы сборки (поле Session.Build.Status).
const (
	BuildIdle      = "idle"      // сборка не запускалась / завершена давно
	BuildRunning   = "running"   // идёт сборка
	BuildDone      = "done"      // успешное завершение
	BuildError     = "error"     // ненулевой код возврата / сбой
	BuildCancelled = "cancelled" // отменена пользователем
)

// Message — сообщение чата в состоянии сессии.
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// BuildState — статус сборки в сессии.
type BuildState struct {
	Status    string    `json:"status"` // idle / running / done / error / cancelled
	Command   string    `json:"command,omitempty"`
	ExitCode  int       `json:"exit_code"`
	OpID      string    `json:"op_id,omitempty"`
	StartedAt time.Time `json:"started_at,omitempty"`
}

// Session — состояние одной сессии (браузерной вкладки, TUI-клиента).
type Session struct {
	ID            string                         `json:"id"`
	CurrentStage  domain.Stage                   `json:"current_stage"`
	StageStatuses map[domain.Stage]domain.Status `json:"stage_statuses"`
	Chat          []Message                      `json:"chat,omitempty"`
	ActiveTaskID  string                         `json:"active_task_id,omitempty"`
	Build         BuildState                     `json:"build"`
	CreatedAt     time.Time                      `json:"created_at"`
	LastActivity  time.Time                      `json:"last_activity"`
}

// clone возвращает копию сессии (срез чата и карта статусов копируются):
// наружу не утекают внутренние указатели.
func (s *Session) clone() Session {
	cp := *s
	cp.Chat = append([]Message(nil), s.Chat...)
	cp.StageStatuses = make(map[domain.Stage]domain.Status, len(s.StageStatuses))
	for k, v := range s.StageStatuses {
		cp.StageStatuses[k] = v
	}
	return cp
}

func newSession(id string, now time.Time) *Session {
	sess := &Session{
		ID:           id,
		CurrentStage: domain.AllStages[0],
		Build:        BuildState{Status: BuildIdle},
		CreatedAt:    now,
		LastActivity: now,
	}
	sess.StageStatuses = make(map[domain.Stage]domain.Status, len(domain.AllStages))
	for _, stage := range domain.AllStages {
		sess.StageStatuses[stage] = domain.Draft
	}
	return sess
}

// --- SessionManager ---------------------------------------------------------

// SessionOptions — параметры SessionManager.
type SessionOptions struct {
	// TTL неактивности сессии (0 → DefaultSessionTTL).
	TTL time.Duration
	// PersistDir — папка JSON-снапшотов (.workplace/sessions). Пусто —
	// состояние только в памяти.
	PersistDir string
	// Now — источник времени для тестов (nil → time.Now).
	Now func() time.Time
}

// SessionManager управляет сессиями: создание, обновление, очистка
// неактивных и persistence. Все публичные методы потокобезопасны.
type SessionManager struct {
	mu         sync.RWMutex
	sessions   map[string]*Session
	ttl        time.Duration
	persistDir string
	now        func() time.Time
}

// NewSessionManager создаёт менеджер. При заданном PersistDir восстанавливает
// сессии из файлов (повреждённые файлы пропускаются).
func NewSessionManager(opts SessionOptions) *SessionManager {
	m := &SessionManager{
		sessions:   make(map[string]*Session),
		ttl:        opts.TTL,
		persistDir: opts.PersistDir,
		now:        opts.Now,
	}
	if m.ttl <= 0 {
		m.ttl = DefaultSessionTTL
	}
	if m.now == nil {
		m.now = time.Now
	}
	if m.persistDir != "" {
		m.restore()
	}
	return m
}

// TTL возвращает таймаут неактивности.
func (m *SessionManager) TTL() time.Duration { return m.ttl }

// GetOrCreate возвращает сессию по ID; при отсутствии создаёт новую.
// Второй результат — «создана ли сейчас» (нужно для выдачи cookie).
func (m *SessionManager) GetOrCreate(id string) (Session, bool) {
	m.mu.RLock()
	if s, ok := m.sessions[id]; ok {
		cp := s.clone()
		m.mu.RUnlock()
		return cp, false
	}
	m.mu.RUnlock()

	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.sessions[id]; ok { // двойная проверка под записью
		return s.clone(), false
	}
	sess := newSession(id, m.now())
	m.sessions[id] = sess
	if m.persistDir != "" {
		_ = m.save(sess) // сбой записи не блокирует создание
	}
	return sess.clone(), true
}

// Snapshot возвращает копию сессии (false — сессия неизвестна).
func (m *SessionManager) Snapshot(id string) (Session, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	s, ok := m.sessions[id]
	if !ok {
		return Session{}, false
	}
	return s.clone(), true
}

// All возвращает копии всех сессий.
func (m *SessionManager) All() []Session {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Session, 0, len(m.sessions))
	for _, s := range m.sessions {
		out = append(out, s.clone())
	}
	return out
}

// Touch обновляет время последней активности.
func (m *SessionManager) Touch(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.sessions[id]; ok {
		s.LastActivity = m.now()
		_ = m.save(s)
	}
}

// SetCurrentStage переключает текущий этап сессии.
func (m *SessionManager) SetCurrentStage(id string, stage domain.Stage) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.sessions[id]; ok && stageIndex(stage) >= 0 {
		s.CurrentStage = stage
		s.LastActivity = m.now()
		_ = m.save(s)
	}
}

// SetStageStatus устанавливает статус этапа сессии.
func (m *SessionManager) SetStageStatus(id string, stage domain.Stage, status domain.Status) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.sessions[id]; ok && stageIndex(stage) >= 0 && domain.IsValidStatus(status) {
		s.StageStatuses[stage] = status
		s.LastActivity = m.now()
		_ = m.save(s)
	}
}

// AppendChat добавляет сообщение в историю чата сессии (с обрезкой).
func (m *SessionManager) AppendChat(id string, msg Message) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.sessions[id]; ok {
		s.Chat = trimMessages(append(s.Chat, msg))
		s.LastActivity = m.now()
		_ = m.save(s)
	}
}

// SetChatAll заменяет историю чата во всех сессиях. Используется web-слоем,
// где история чата серверная (общая для workspace) и зеркалится в состояние
// каждой сессии для снапшота /api/session.
func (m *SessionManager) SetChatAll(msgs []Message) {
	cp := trimMessages(msgs)
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.sessions {
		s.Chat = append([]Message(nil), cp...)
		_ = m.save(s)
	}
}

// SetActiveTask задаёт активную задачу (ID истории/фичи; пусто — сброс).
func (m *SessionManager) SetActiveTask(id, taskID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.sessions[id]; ok {
		s.ActiveTaskID = taskID
		s.LastActivity = m.now()
		_ = m.save(s)
	}
}

// SetBuildState обновляет статус сборки сессии.
func (m *SessionManager) SetBuildState(id string, st BuildState) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.sessions[id]; ok {
		s.Build = st
		s.LastActivity = m.now()
		_ = m.save(s)
	}
}

// Delete удаляет сессию (и файл снапшота).
func (m *SessionManager) Delete(id string) {
	m.mu.Lock()
	delete(m.sessions, id)
	m.mu.Unlock()
	m.removeFile(id)
}

// Cleanup удаляет неактивные сессии (LastActivity старше TTL) и возвращает
// их ID. Вызывается сервером периодически или перед выдачей новой сессии.
func (m *SessionManager) Cleanup() []string {
	now := m.now()
	m.mu.Lock()
	var removed []string
	for id, s := range m.sessions {
		if now.Sub(s.LastActivity) > m.ttl {
			delete(m.sessions, id)
			removed = append(removed, id)
		}
	}
	m.mu.Unlock()
	for _, id := range removed {
		m.removeFile(id)
	}
	return removed
}

// --- Persistence -------------------------------------------------------------

func (m *SessionManager) filePath(id string) string {
	return filepath.Join(m.persistDir, id+".json")
}

func (m *SessionManager) removeFile(id string) {
	if m.persistDir == "" || !validSessionID(id) {
		return
	}
	_ = os.Remove(m.filePath(id))
}

// save атомарно записывает снапшот сессии (tmp + rename, права 0600).
func (m *SessionManager) save(sess *Session) error {
	if m.persistDir == "" || !validSessionID(sess.ID) {
		return nil
	}
	data, err := json.MarshalIndent(struct {
		Version int      `json:"version"`
		Session *Session `json:"session"`
	}{Version: sessionFileVersion, Session: sess}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(m.persistDir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(m.persistDir, ".session-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), m.filePath(sess.ID))
}

// restore загружает сессии из папки persistence. Битые файлы и неизвестные
// ID пропускаются; неизвестный этап заменяется первым из AllStages.
func (m *SessionManager) restore() {
	entries, err := os.ReadDir(m.persistDir)
	if err != nil {
		return // папки нет или не читается — начинаем с пустого состояния
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".json")
		if !validSessionID(id) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(m.persistDir, e.Name()))
		if err != nil {
			continue
		}
		var f struct {
			Version int      `json:"version"`
			Session *Session `json:"session"`
		}
		if err := json.Unmarshal(data, &f); err != nil || f.Session == nil || f.Version != sessionFileVersion {
			continue
		}
		sess := f.Session
		sess.ID = id
		if stageIndex(sess.CurrentStage) < 0 {
			sess.CurrentStage = domain.AllStages[0]
		}
		statuses := make(map[domain.Stage]domain.Status, len(domain.AllStages))
		for _, st := range domain.AllStages {
			statuses[st] = domain.Draft
		}
		for st, status := range sess.StageStatuses {
			if stageIndex(st) >= 0 && domain.IsValidStatus(status) {
				statuses[st] = status
			}
		}
		sess.StageStatuses = statuses
		if sess.Build.Status == "" {
			sess.Build.Status = BuildIdle
		}
		sess.Chat = trimMessages(sess.Chat)
		m.sessions[id] = sess
	}
}

// --- helpers -----------------------------------------------------------------

// validSessionID — ID сессии: hex-строка длиной 8..64 (защита от path
// traversal в именах файлов снапшотов).
func validSessionID(id string) bool {
	if len(id) < 8 || len(id) > 64 {
		return false
	}
	for _, c := range []byte(id) {
		switch {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'f':
		default:
			return false
		}
	}
	return true
}

// trimMessages оставляет последние MaxChatMessages сообщений; история всегда
// начинается с вопроса пользователя.
func trimMessages(h []Message) []Message {
	if len(h) <= MaxChatMessages {
		return h
	}
	h = append([]Message(nil), h[len(h)-MaxChatMessages:]...)
	for len(h) > 0 && h[0].Role != "user" {
		h = h[1:]
	}
	return h
}
