// REST API воркспейсов (вызов из UI):
//
//	GET  /api/v1/workspace/current  — текущий каталог воркспейса
//	POST /api/v1/workspace/switch   — переключить контекст {"path": "/new/path"}
//
// SwitchWorkspace: отмена фоновых задач (сборки, сессии агента) → ожидание
// завершения с таймаутом 5 секунд → перепривязка сервисов к новому пути →
// уведомление слушателей (rebind агента/сборки, инвалидация кэшей,
// SSE-событие workspace_switched). После успеха UI перезагружает данные
// сайдбара и чата.
package web

import (
	"net/http"
	"strings"
)

// registerWorkspaceRoutes регистрирует маршруты воркспейсов (вызывается
// из New всегда: если Options.Workspace не задан, обработчики отвечают 501).
func (s *Server) registerWorkspaceRoutes() {
	s.route("GET", "/api/v1/workspace/current", s.handleWorkspaceCurrent)
	s.route("POST", "/api/v1/workspace/switch", s.handleWorkspaceSwitch)
}

// workspaceSwitchRequest — тело POST /api/v1/workspace/switch.
type workspaceSwitchRequest struct {
	Path string `json:"path"`
}

// handleWorkspaceCurrent — GET /api/v1/workspace/current.
func (s *Server) handleWorkspaceCurrent(w http.ResponseWriter, _ *http.Request) {
	if s.workspace == nil {
		writeError(w, http.StatusNotImplemented, "воркспейсы не настроены")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"dir": s.workspace.Dir()})
}

// handleWorkspaceSwitch — POST /api/v1/workspace/switch.
func (s *Server) handleWorkspaceSwitch(w http.ResponseWriter, r *http.Request) {
	if s.workspace == nil {
		writeError(w, http.StatusNotImplemented, "воркспейсы не настроены")
		return
	}
	var req workspaceSwitchRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	dir := strings.TrimSpace(req.Path)
	if dir == "" {
		writeError(w, http.StatusBadRequest, "пустой path")
		return
	}

	old := s.workspace.Dir()
	if err := s.workspace.SwitchWorkspace(dir); err != nil {
		// Ошибки SwitchWorkspace — проблемы пути (не существует, не директория,
		// недоступен): клиентские 400 с диагностикой.
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"dir":          s.workspace.Dir(),
		"previous_dir": old,
	})
}
