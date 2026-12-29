// REST API управления проектами:
//
//	GET    /api/projects             — список проектов
//	POST   /api/projects             — создание проекта
//	PUT    /api/projects/{id}        — обновление проекта
//	DELETE /api/projects/{id}        — удаление проекта
//	POST   /api/projects/{id}/select — переключение активного проекта
//	POST   /api/projects/{id}/init   — создание папки + git init + select
//
// Бизнес-логика — в app.ProjectManager; контроллер сериализует запросы
// и маппит ошибки хранилища на HTTP-статусы. Если настроен менеджер
// воркспейсов (Options.Workspace), успешный select дополнительно переключает
// контекст приложения на репозиторий проекта через WorkspaceManager.
// SwitchWorkspace (отмена фоновых задач, ожидание 5 секунд, перепривязка
// сервисов); сбой переключения не ломает select — возвращается предупреждение.
package web

import (
	"errors"
	"net/http"
	"strings"

	"github.com/mvtataurov-tech/workplace/internal/app"
	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/storage"
)

// registerProjectRoutes регистрирует маршруты проектов (вызывается из New).
// Как и у таск-трекера, при nil-сервисе обработчики отвечают 501.
func (s *Server) registerProjectRoutes() {
	s.route("GET", "/api/projects", s.handleProjectsList)
	s.route("POST", "/api/projects", s.handleProjectsCreate)
	// Префикс /api/projects/<id>[/<action>] — go 1.21 без шаблонов маршрутов.
	s.mux.HandleFunc("/api/projects/", s.handleProjectsPrefix)
}

// projectErrorStatus маппит ошибки менеджера/хранилища на HTTP-статус.
func projectErrorStatus(err error) int {
	if errors.Is(err, storage.ErrNotFound) {
		return http.StatusNotFound
	}
	return http.StatusBadRequest
}

// handleProjectsList — GET /api/projects: список проектов.
func (s *Server) handleProjectsList(w http.ResponseWriter, _ *http.Request) {
	if s.projects == nil {
		writeError(w, http.StatusNotImplemented, "проекты не настроены")
		return
	}
	list, err := s.projects.List()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if list == nil {
		list = []*domain.Project{}
	}
	writeJSON(w, http.StatusOK, list)
}

// handleProjectsCreate — POST /api/projects: создание проекта.
func (s *Server) handleProjectsCreate(w http.ResponseWriter, r *http.Request) {
	if s.projects == nil {
		writeError(w, http.StatusNotImplemented, "проекты не настроены")
		return
	}
	var req domain.ProjectRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	p, err := projectFromRequest("", &req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.projects.Create(p); err != nil {
		writeError(w, projectErrorStatus(err), err.Error())
		return
	}
	s.hub.Publish(Event{Type: "project_created", Data: map[string]any{"id": p.ID}})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "project": p})
}

// projectFromRequest собирает доменный проект из DTO (поля обрезаются
// по пробелам, как в обработчиках задач). Пустой режим: при создании —
// ModeProduction, при обновлении (id != "") — сохраняется прежний.
func projectFromRequest(id string, req *domain.ProjectRequest) (*domain.Project, error) {
	var mode domain.ProjectMode
	if id == "" || strings.TrimSpace(req.Mode) != "" {
		var err error
		mode, err = domain.ParseProjectMode(req.Mode)
		if err != nil {
			return nil, err
		}
	}
	return &domain.Project{
		ID:             id,
		Name:           strings.TrimSpace(req.Name),
		RepositoryPath: strings.TrimSpace(req.RepositoryPath),
		Description:    strings.TrimSpace(req.Description),
		Mode:           mode,
	}, nil
}

// handleProjectsPrefix — диспетчер префикса /api/projects/:
// PUT/DELETE /api/projects/{id}, POST /api/projects/{id}/select|init.
func (s *Server) handleProjectsPrefix(w http.ResponseWriter, r *http.Request) {
	if s.projects == nil {
		writeError(w, http.StatusNotImplemented, "проекты не настроены")
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/api/projects/")
	parts := strings.SplitN(rest, "/", 2)
	id := parts[0]
	action := ""
	if len(parts) == 2 {
		action = parts[1]
	}
	if id == "" {
		writeError(w, http.StatusNotFound, "неизвестный путь: "+r.URL.Path)
		return
	}

	switch action {
	case "":
		switch r.Method {
		case http.MethodPut:
			s.handleProjectUpdate(w, r, id)
		case http.MethodDelete:
			s.handleProjectDelete(w, id)
		default:
			w.Header().Set("Allow", "PUT, DELETE")
			writeError(w, http.StatusMethodNotAllowed, "метод не поддерживается")
		}
	case "select":
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			writeError(w, http.StatusMethodNotAllowed, "метод не поддерживается")
			return
		}
		s.handleProjectSelect(w, id, false)
	case "init":
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			writeError(w, http.StatusMethodNotAllowed, "метод не поддерживается")
			return
		}
		s.handleProjectSelect(w, id, true)
	default:
		writeError(w, http.StatusNotFound, "эндпоинт не найден")
	}
}

// handleProjectUpdate — PUT /api/projects/{id}.
func (s *Server) handleProjectUpdate(w http.ResponseWriter, r *http.Request, id string) {
	var req domain.ProjectRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	p, err := projectFromRequest(id, &req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.projects.Update(p); err != nil {
		writeError(w, projectErrorStatus(err), err.Error())
		return
	}
	updated, err := s.projects.Get(id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.hub.Publish(Event{Type: "project_updated", Data: map[string]any{"id": id}})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "project": updated})
}

// handleProjectDelete — DELETE /api/projects/{id}.
func (s *Server) handleProjectDelete(w http.ResponseWriter, id string) {
	if err := s.projects.Delete(id); err != nil {
		writeError(w, projectErrorStatus(err), err.Error())
		return
	}
	s.hub.Publish(Event{Type: "project_deleted", Data: map[string]any{"id": id}})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
}

// handleProjectSelect — POST /api/projects/{id}/select (init=true —
// POST /api/projects/{id}/init: создать папку, git init, затем select).
// При настроенном менеджере воркспейсов репозиторий проекта дополнительно
// становится активным контекстом приложения (SwitchWorkspace); сбой
// переключения возвращается как workspace_warning, не ломая select.
func (s *Server) handleProjectSelect(w http.ResponseWriter, id string, init bool) {
	var res *app.SelectResult
	var err error
	if init {
		res, err = s.projects.InitAndSelect(id)
	} else {
		res, err = s.projects.Select(id)
	}
	if err != nil {
		status := projectErrorStatus(err)
		if init && status == http.StatusBadRequest {
			status = http.StatusInternalServerError // сбой git init / создания папки
		}
		writeError(w, status, err.Error())
		return
	}

	workspaceWarning := ""
	if s.workspace != nil && !res.NeedsInit {
		if werr := s.workspace.SwitchWorkspace(res.Project.RepositoryPath); werr != nil {
			workspaceWarning = "воркспейс не переключён: " + werr.Error()
		}
	}
	if !res.NeedsInit {
		s.hub.Publish(Event{Type: "project_selected", Data: map[string]any{
			"id": id, "mode": string(res.Project.Mode),
		}})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                true,
		"project":           res.Project,
		"needs_init":        res.NeedsInit,
		"workspace_warning": workspaceWarning,
	})
}
