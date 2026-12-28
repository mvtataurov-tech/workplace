// AGENT-UI-03/04: HTTP-обработчики веб-API агента.
//
//	POST /api/agent/run                    — запустить агента → {session_id}
//	GET  /api/agent/session/{id}           — состояние сессии
//	POST /api/agent/session/{id}/cancel    — отмена выполнения
//	POST /api/agent/session/{id}/approve   — подтверждение операции {approved}
//	POST /api/agent/session/{id}/accept    — принять изменения (merge + stash pop)
//	POST /api/agent/session/{id}/discard   — отменить изменения (ветка + stash pop)
//	GET  /api/agent/session/{id}/stream    — SSE-поток событий агента
//	GET  /api/agent/sessions               — история сессий
package web

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/mvtataurov-tech/workplace/internal/app/agent"
)

// registerAgentRoutes регистрирует маршруты агента (вызывается из New,
// если Options.Agent задан).
func (s *Server) registerAgentRoutes() {
	s.route("POST", "/api/agent/run", s.handleAgentRun)
	s.route("GET", "/api/agent/sessions", s.handleAgentSessions)
	// Префикс /api/agent/session/<id>[/<action>] — go 1.21 без шаблонов маршрутов.
	s.mux.HandleFunc("/api/agent/session/", s.handleAgentSessionPrefix)
}

// agentRunRequestDTO — тело POST /api/agent/run.
type agentRunRequestDTO struct {
	Task   string             `json:"task"`
	Config *agent.AgentConfig `json:"config,omitempty"` // переопределение конфигурации
}

// handleAgentRun — POST /api/agent/run: запуск агента в горутине.
func (s *Server) handleAgentRun(w http.ResponseWriter, r *http.Request) {
	if s.agents == nil {
		writeError(w, http.StatusNotImplemented, "агент не настроен")
		return
	}
	var req agentRunRequestDTO
	if !decodeJSON(w, r, &req) {
		return
	}
	task := strings.TrimSpace(req.Task)
	if task == "" {
		writeError(w, http.StatusBadRequest, "пустая задача")
		return
	}

	sess, err := s.agents.Run(AgentRunRequest{Task: task, Config: req.Config})
	if err != nil {
		if errors.Is(err, errWorkspaceBusy) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"session_id": sess.id})
}

// handleAgentSessions — GET /api/agent/sessions: история сессий.
func (s *Server) handleAgentSessions(w http.ResponseWriter, _ *http.Request) {
	if s.agents == nil {
		writeError(w, http.StatusNotImplemented, "агент не настроен")
		return
	}
	writeJSON(w, http.StatusOK, s.agents.List())
}

// handleAgentSessionPrefix разбирает /api/agent/session/{id}[/<action>].
func (s *Server) handleAgentSessionPrefix(w http.ResponseWriter, r *http.Request) {
	if s.agents == nil {
		writeError(w, http.StatusNotFound, "сессия агента не найдена")
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/api/agent/session/")
	parts := strings.SplitN(rest, "/", 2)
	id := parts[0]
	action := ""
	if len(parts) == 2 {
		action = parts[1]
	}

	sess, ok := s.agents.Get(id)
	if !ok || !validSessionID(id) {
		writeError(w, http.StatusNotFound, "сессия агента не найдена")
		return
	}

	switch action {
	case "":
		// GET /api/agent/session/{id} — состояние.
		if r.Method != http.MethodGet {
			writeError(w, http.StatusMethodNotAllowed, "метод не поддерживается")
			return
		}
		writeJSON(w, http.StatusOK, sess.snapshot())

	case "cancel":
		// POST .../cancel — отмена выполнения.
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "метод не поддерживается")
			return
		}
		if !s.agents.Cancel(id) {
			writeError(w, http.StatusConflict, "сессия не выполняется")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})

	case "approve":
		// POST .../approve — решение по подтверждению операции.
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "метод не поддерживается")
			return
		}
		var req struct {
			Approved bool `json:"approved"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		if !s.agents.Approve(id, req.Approved) {
			writeError(w, http.StatusConflict, "подтверждение не ожидается")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})

	case "accept":
		// POST .../accept — принять изменения агента (merge + pop stash).
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "метод не поддерживается")
			return
		}
		if err := s.agents.AcceptWorkspace(id); err != nil {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})

	case "discard":
		// POST .../discard — отменить изменения агента (удалить ветку + pop stash).
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "метод не поддерживается")
			return
		}
		if err := s.agents.DiscardWorkspace(id); err != nil {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})

	case "stream":
		// GET .../stream — SSE-поток событий агента.
		if r.Method != http.MethodGet {
			writeError(w, http.StatusMethodNotAllowed, "метод не поддерживается")
			return
		}
		s.handleAgentStream(w, r, sess)

	default:
		writeError(w, http.StatusNotFound, "эндпоинт не найден")
	}
}

// handleAgentStream — SSE-стрим сессии: сначала реплей буфера событий,
// затем live-события плюс keepalive-пинги (AGENT-UI-04).
func (s *Server) handleAgentStream(w http.ResponseWriter, r *http.Request, sess *webAgentSession) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "стриминг не поддерживается")
		return
	}

	// Подписка ДО чтения буфера: события между реплеем и подпиской не теряем.
	ch, unsub := sess.subscribe()
	defer unsub()

	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	// Реплей накопленных событий (включая терминальное, если сессия завершена).
	for _, ev := range sess.buffered() {
		if !sse(w, flusher, ev.Type, ev.Data) {
			return
		}
	}

	ping := time.NewTicker(s.agents.StreamKeepalive())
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
