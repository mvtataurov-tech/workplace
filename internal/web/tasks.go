// REST API таск-трекера: дерево Epic → Feature → Story, синхронизация
// статусов с pull request'ами и создание задач. Бизнес-логика — в
// app.TaskService; контроллер только сериализует и публикует события.
package web

import (
	"net/http"
	"strings"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

type storyRequest struct {
	ID       string `json:"id"`
	ParentID string `json:"parent_id"`
	Title    string `json:"title"`
	Status   string `json:"status"`
	Priority string `json:"priority"`
	Content  string `json:"content"`
}

type featureRequest struct {
	ID       string `json:"id"`
	ParentID string `json:"parent_id"`
	Title    string `json:"title"`
	Status   string `json:"status"`
	Priority string `json:"priority"`
	Content  string `json:"content"`
}

// handleTasksTree — GET /api/tasks/tree.
func (s *Server) handleTasksTree(w http.ResponseWriter, r *http.Request) {
	if s.tasks == nil {
		writeError(w, http.StatusNotImplemented, "таск-трекер не настроен")
		return
	}
	tree, err := s.tasks.Tree()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, tree)
}

// handleTasksSync — POST /api/tasks/sync: сверка статусов историй с PR.
func (s *Server) handleTasksSync(w http.ResponseWriter, _ *http.Request) {
	if s.tasks == nil {
		writeError(w, http.StatusNotImplemented, "таск-трекер не настроен")
		return
	}
	changed, err := s.tasks.SyncStatuses()
	if err != nil && len(changed) == 0 {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.hub.Publish(Event{
		Type: "tasks_synced",
		Data: map[string]any{"changed": changed},
	})
	resp := map[string]any{"ok": true, "changed": changed}
	if err != nil {
		// Часть историй не синхронизировалась — предупреждение без 500.
		resp["warnings"] = []string{err.Error()}
	}
	writeJSON(w, http.StatusOK, resp)
}

// handleTasksStory — POST /api/tasks/story: создание истории (с веткой).
func (s *Server) handleTasksStory(w http.ResponseWriter, r *http.Request) {
	if s.tasks == nil {
		writeError(w, http.StatusNotImplemented, "таск-трекер не настроен")
		return
	}
	var req storyRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	st := &domain.Story{
		ID:       strings.TrimSpace(req.ID),
		ParentID: strings.TrimSpace(req.ParentID),
		Title:    strings.TrimSpace(req.Title),
		Content:  req.Content,
	}
	if st.Status != "" {
		parsed, err := domain.ParseTaskStatus(st.Status)
		if err != nil {
			writeError(w, http.StatusBadRequest, "неизвестный статуса: "+st.Status)
			return
		}
		st.Status = parsed
	}
	if st.Priority != "" {
		p := domain.Priority(strings.ToLower(st.Priority))
		if !domain.IsValidPriority(p) {
			writeError(w, http.StatusBadRequest, "неизвестный приоритет: "+st.Priority)
			return
		}
		st.Priority = p
	}
	if err := s.tasks.CreateStory(st); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.hub.Publish(Event{
		Type: "task_updated",
		Data: map[string]any{"kind": "story", "id": st.ID, "status": string(st.Status), "branch": st.Branch},
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": st.ID, "branch": st.Branch})
}

// handleTasksFeature — POST /api/tasks/feature: создание фичи.
func (s *Server) handleTasksFeature(w http.ResponseWriter, r *http.Request) {
	if s.tasks == nil {
		writeError(w, http.StatusNotImplemented, "таск-трекер не настроен")
		return
	}
	var req featureRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	f := &domain.Feature{
		ID:       strings.TrimSpace(req.ID),
		ParentID: strings.TrimSpace(req.ParentID),
		Title:    strings.TrimSpace(req.Title),
		Content:  req.Content,
	}
	if f.Status != "" {
		parsed, err := domain.ParseTaskStatus(f.Status)
		if err != nil {
			writeError(w, http.StatusBadRequest, "неизвестный статус: "+f.Status)
			return
		}
		f.Status = parsed
	}
	if f.Priority != "" {
		p := domain.Priority(strings.ToLower(f.Priority))
		if !domain.IsValidPriority(p) {
			writeError(w, http.StatusBadRequest, "неизвестный приоритет: "+f.Priority)
			return
		}
		f.Priority = p
	}
	if err := s.tasks.CreateFeature(f); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.hub.Publish(Event{
		Type: "task_updated",
		Data: map[string]any{"kind": "feature", "id": f.ID, "status": string(f.Status)},
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": f.ID})
}
