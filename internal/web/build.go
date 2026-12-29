// BuildService — запуск shell-команд сборки с построчным стримингом
// stdout/stderr в SSE-hub (типы событий build_stdout / build_stderr /
// build_done), отмена операции и статус. Статус сборки зеркалится в
// SessionManager, чтобы его видел и TUI, и снапшот /api/session.
//
// Интеграция с воркспейсами: контекст сборки производный от поколения
// фоновых задач app.WorkspaceManager — переключение проекта отменяет
// активную сборку (context canceled → статус cancelled), а сам pump
// регистрируется через Track, чтобы SwitchWorkspace дождал её завершения.
package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/mvtataurov-tech/workplace/internal/app"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/shell"
)

// errBuildBusy — сборка уже выполняется (одновременно — одна).
var errBuildBusy = errors.New("build: сборка уже выполняется")

// buildInfo — данные запущенной операции.
type buildInfo struct {
	ID        string    `json:"id"`
	Command   string    `json:"command"`
	StartedAt time.Time `json:"started_at"`
}

// buildResult — итог завершённой сборки.
type buildResult struct {
	ID         string    `json:"id"`
	Command    string    `json:"command"`
	Status     string    `json:"status"` // done / error / cancelled
	ExitCode   int       `json:"exit_code"`
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
}

type runningBuild struct {
	info    buildInfo
	cancel  context.CancelFunc
	session string
}

// BuildService управляет единственной активной сборкой.
type BuildService struct {
	mu        sync.Mutex
	runner    shell.ErrorShellRunner
	hub       *Hub
	sessions  *app.SessionManager
	workDir   string
	cur       *runningBuild
	last      *buildResult
	workspace *app.WorkspaceManager // nil — изоляция воркспейсов выключена
}

// NewBuildService создаёт сервис. runner может быть nil — тогда запуск
// сборки возвращает ошибку «не настроен».
func NewBuildService(runner shell.ErrorShellRunner, hub *Hub, sessions *app.SessionManager) *BuildService {
	return &BuildService{runner: runner, hub: hub, sessions: sessions}
}

// SetWorkDir задаёт рабочую директорию команд сборки.
func (b *BuildService) SetWorkDir(dir string) { b.workDir = dir }

// SetWorkspace включает управление воркспейсом: контекст сборок производный
// от поколения фоновых задач менеджера, pump регистрируется через Track.
func (b *BuildService) SetWorkspace(w *app.WorkspaceManager) { b.workspace = w }

// Start запускает команду сборки; строки вывода транслируются в hub.
func (b *BuildService) Start(command, sessionID string) (*buildInfo, error) {
	b.mu.Lock()
	if b.runner == nil {
		b.mu.Unlock()
		return nil, errors.New("build: shell runner не настроен")
	}
	if b.cur != nil {
		busy := b.cur.info
		b.mu.Unlock()
		return &busy, errBuildBusy
	}

	id := newSessionID()
	// Контекст сборки производный от поколения воркспейса: переключение
	// проекта отменяет активную сборку (context canceled).
	ctx, cancel := context.WithCancel(context.Background())
	if b.workspace != nil {
		ctx, cancel = context.WithCancel(b.workspace.BackgroundContext())
	}
	stdout, stderr, done, err := b.runner.StreamEx(ctx, command, b.workDir)
	if err != nil {
		cancel()
		b.mu.Unlock()
		return nil, err
	}

	op := &runningBuild{
		info:    buildInfo{ID: id, Command: command, StartedAt: time.Now()},
		cancel:  cancel,
		session: sessionID,
	}
	b.cur = op
	b.last = nil
	b.mu.Unlock()

	if b.sessions != nil {
		b.sessions.SetBuildState(sessionID, app.BuildState{
			Status:    app.BuildRunning,
			Command:   command,
			OpID:      id,
			StartedAt: op.info.StartedAt,
		})
	}
	b.hub.Publish(Event{Type: "build_started", Data: map[string]any{
		"op_id": id, "command": command,
	}})

	// Pump регистрируется в менеджере воркспейсов: SwitchWorkspace ждёт
	// его завершения (с таймаутом), прежде чем перепривязывать сервисы.
	var bgDone func()
	if b.workspace != nil {
		bgDone = b.workspace.Track()
	}
	go func() {
		if bgDone != nil {
			defer bgDone()
		}
		b.pump(op, stdout, stderr, done)
	}()
	cp := op.info
	return &cp, nil
}

// pump транслирует строки вывода в hub и фиксирует итог сборки.
func (b *BuildService) pump(op *runningBuild, stdout, stderr <-chan string, done <-chan error) {
	var wg sync.WaitGroup
	wg.Add(2)
	fan := func(ch <-chan string, stream string) {
		defer wg.Done()
		for line := range ch {
			b.hub.Publish(Event{Type: "build_" + stream, Data: map[string]any{
				"op_id": op.info.ID, "line": line,
			}})
		}
	}
	go fan(stdout, "stdout")
	go fan(stderr, "stderr")
	wg.Wait()

	err := <-done // гарантированно одно значение после закрытия каналов

	status := app.BuildDone
	switch {
	case err == nil:
	case errors.Is(err, context.Canceled):
		status = app.BuildCancelled
	default:
		status = app.BuildError
	}
	exitCode := 0
	var ee *shell.ExitError
	if errors.As(err, &ee) {
		exitCode = ee.ExitCode
	}

	res := buildResult{
		ID:         op.info.ID,
		Command:    op.info.Command,
		Status:     status,
		ExitCode:   exitCode,
		StartedAt:  op.info.StartedAt,
		FinishedAt: time.Now(),
	}

	b.mu.Lock()
	if b.cur == op {
		b.cur = nil
	}
	b.last = &res
	b.mu.Unlock()

	if b.sessions != nil {
		b.sessions.SetBuildState(op.session, app.BuildState{
			Status:     status,
			Command:    op.info.Command,
			ExitCode:   exitCode,
			OpID:       op.info.ID,
			StartedAt:  op.info.StartedAt,
		})
	}
	b.hub.Publish(Event{Type: "build_done", Data: map[string]any{
		"op_id": res.ID, "status": status, "exit_code": exitCode,
	}})
}

// Cancel отменяет активную сборку (id — пусто или ID операции).
func (b *BuildService) Cancel(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cur == nil {
		return false
	}
	if id != "" && id != b.cur.info.ID {
		return false
	}
	b.cur.cancel()
	return true
}

// BuildStatus — текущее состояние сборки для GET /api/build/status.
type BuildStatus struct {
	Running bool         `json:"running"`
	Current *buildInfo   `json:"current,omitempty"`
	Last    *buildResult `json:"last,omitempty"`
}

// Status возвращает снимок состояния сервиса.
func (b *BuildService) Status() BuildStatus {
	b.mu.Lock()
	defer b.mu.Unlock()
	st := BuildStatus{Last: b.last}
	if b.cur != nil {
		cp := b.cur.info
		st.Running = true
		st.Current = &cp
	}
	return st
}

// --- HTTP-обработчики --------------------------------------------------------

type buildStartRequest struct {
	Command string `json:"command"`
}

type buildCancelRequest struct {
	ID string `json:"id"`
}

// handleBuildStart — POST /api/build/start.
func (s *Server) handleBuildStart(w http.ResponseWriter, r *http.Request) {
	var req buildStartRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	command := strings.TrimSpace(req.Command)
	if command == "" {
		writeError(w, http.StatusBadRequest, "пустая команда")
		return
	}
	info, err := s.build.Start(command, sessionCtxID(r))
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, info)
	case errors.Is(err, errBuildBusy):
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": "сборка уже выполняется", "current": info,
		})
	default:
		writeError(w, http.StatusInternalServerError, err.Error())
	}
}

// handleBuildCancel — POST /api/build/cancel (тело {"id": ...} опционально).
func (s *Server) handleBuildCancel(w http.ResponseWriter, r *http.Request) {
	var req buildCancelRequest
	if r.Body != nil && r.ContentLength > 0 {
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			// Битое тело — не ошибка: отменяем текущую операцию.
			req.ID = ""
		}
	}
	if s.build.Cancel(req.ID) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	writeError(w, http.StatusNotFound, "активная сборка не найдена")
}

// handleBuildStatus — GET /api/build/status.
func (s *Server) handleBuildStatus(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.build.Status())
}

// handleBuildStream — GET /api/build/stream: SSE-поток строк сборки
// (build_stdout / build_stderr / build_done) плюс текущий статус при
// подключении.
func (s *Server) handleBuildStream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "стриминг не поддерживается")
		return
	}

	// Подписка ДО чтения статуса: строки между статусом и подпиской не теряем.
	ch, unsub := s.hub.Subscribe(func(ev Event) bool {
		switch ev.Type {
		case "build_stdout", "build_stderr", "build_done":
			return true
		}
		return false
	})
	defer unsub()

	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	if !sse(w, flusher, "status", s.build.Status()) {
		return
	}

	ping := time.NewTicker(heartbeatInterval)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return // клиент отключился
		case <-ping.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case ev, open := <-ch:
			if !open {
				return
			}
			if !sse(w, flusher, ev.Type, ev.Data) {
				return
			}
		}
	}
}
