// REST API проектов: CRUD над сущностью domain.Project поверх ProjectStore
// (файл .workplace/projects.json) и выбор активного проекта. Смена контекста
// дополнительно транслируется подписчикам SSE (/api/events) событием
// project_selected, чтобы фронтенд знал о смене без ручного обновления;
// состояние всегда можно перечитать через GET /api/projects.
package web

import (
	"errors"
	"net/http"
	"strings"

	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/storage"
)

// projectRequest — тело запросов создания и обновления проекта.
type projectRequest struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	RepositoryPath string `json:"repository_path"`
	Description    string `json:"description"`
	IsActive       bool   `json:"is_active"`
}

// ListProjects — GET /api/projects: все проекты, отсортированные по ID.
func (s *Server) ListProjects(w http.ResponseWriter, _ *http.Request) {
	if s.projects == nil {
		writeError(w, http.StatusNotImplemented, "хранилище проектов не настроено")
		return
	}
	projects, err := s.projects.GetAll()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if projects == nil {
		projects = []*domain.Project{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"projects": projects})
}

// CreateProject — POST /api/projects: создание проекта. Дубликат ID → 409,
// ошибка валидации → 400.
func (s *Server) CreateProject(w http.ResponseWriter, r *http.Request) {
	if s.projects == nil {
		writeError(w, http.StatusNotImplemented, "хранилище проектов не настроено")
		return
	}
	var req projectRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	p := &domain.Project{
		ID:             strings.TrimSpace(req.ID),
		Name:           strings.TrimSpace(req.Name),
		RepositoryPath: strings.TrimSpace(req.RepositoryPath),
		Description:    req.Description,
		IsActive:       req.IsActive,
	}
	if err := s.projects.Create(p); err != nil {
		switch {
		case errors.Is(err, storage.ErrProjectExists):
			writeError(w, http.StatusConflict, "проект "+p.ID+" уже существует")
		default:
			writeError(w, http.StatusBadRequest, err.Error())
		}
		return
	}
	s.hub.Publish(Event{
		Type: "project_created",
		Data: map[string]any{"id": p.ID},
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "project": p})
}

// UpdateProject — PUT /api/projects/{id}: полное обновление проекта.
// ID берётся из пути (приоритетнее тела). Не найден → 404.
func (s *Server) UpdateProject(w http.ResponseWriter, r *http.Request, id string) {
	if s.projects == nil {
		writeError(w, http.StatusNotImplemented, "хранилище проектов не настроено")
		return
	}
	var req projectRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	p := &domain.Project{
		ID:             id,
		Name:           strings.TrimSpace(req.Name),
		RepositoryPath: strings.TrimSpace(req.RepositoryPath),
		Description:    req.Description,
		IsActive:       req.IsActive,
	}
	if err := s.projects.Update(p); err != nil {
		switch {
		case errors.Is(err, storage.ErrNotFound):
			writeError(w, http.StatusNotFound, "проект "+id+" не найден")
		default:
			writeError(w, http.StatusBadRequest, err.Error())
		}
		return
	}
	s.hub.Publish(Event{
		Type: "project_updated",
		Data: map[string]any{"id": id},
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "project": p})
}

// DeleteProject — DELETE /api/projects/{id}: удаление проекта.
func (s *Server) DeleteProject(w http.ResponseWriter, _ *http.Request, id string) {
	if s.projects == nil {
		writeError(w, http.StatusNotImplemented, "хранилище проектов не настроено")
		return
	}
	if err := s.projects.Delete(id); err != nil {
		switch {
		case errors.Is(err, storage.ErrNotFound):
			writeError(w, http.StatusNotFound, "проект "+id+" не найден")
		default:
			writeError(w, http.StatusInternalServerError, err.Error())
		}
		return
	}
	s.hub.Publish(Event{
		Type: "project_deleted",
		Data: map[string]any{"id": id},
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
}

// SelectProject — POST /api/projects/{id}/select: делает проект активным
// (SetActive в хранилище) и публикует подписчикам SSE событие
// project_selected, чтобы фронтенд узнал о смене контекста. Ответ содержит
// и успешный статус — клиент может не слушать SSE.
func (s *Server) SelectProject(w http.ResponseWriter, _ *http.Request, id string) {
	if s.projects == nil {
		writeError(w, http.StatusNotImplemented, "хранилище проектов не настроено")
		return
	}
	if err := s.projects.SetActive(id); err != nil {
		switch {
		case errors.Is(err, storage.ErrNotFound):
			writeError(w, http.StatusNotFound, "проект "+id+" не найден")
		default:
			writeError(w, http.StatusInternalServerError, err.Error())
		}
		return
	}
	s.hub.Publish(Event{
		Type: "project_selected",
		Data: map[string]any{"id": id},
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
}

// handleProjectsPrefix — диспетчер префикса /api/projects/: PUT/DELETE /{id}
// и POST /{id}/select. Точные пути (GET/POST /api/projects) зарегистрированы
// отдельно и ServeMux'ом имеют приоритет.
func (s *Server) handleProjectsPrefix(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/projects/")
	switch {
	case strings.HasSuffix(rest, "/select"):
		id := strings.TrimSuffix(rest, "/select")
		if id == "" || strings.Contains(id, "/") {
			writeError(w, http.StatusNotFound, "неизвестный путь: "+r.URL.Path)
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			writeError(w, http.StatusMethodNotAllowed, "метод не поддерживается")
			return
		}
		s.SelectProject(w, r, id)
	default:
		id := rest
		if id == "" || strings.Contains(id, "/") {
			writeError(w, http.StatusNotFound, "неизвестный путь: "+r.URL.Path)
			return
		}
		switch r.Method {
		case http.MethodPut:
			s.UpdateProject(w, r, id)
		case http.MethodDelete:
			s.DeleteProject(w, r, id)
		default:
			w.Header().Set("Allow", "PUT, DELETE")
			writeError(w, http.StatusMethodNotAllowed, "метод не поддерживается")
		}
	}
}
