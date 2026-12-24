// REST API таск-трекера: дерево Epic → Feature → Story, синхронизация
// статусов с pull request'ами, создание задач и смена статуса. Бизнес-логика —
// в app.TaskService; контроллер сериализует, кэширует дерево (инвалидация при
// изменениях) и публикует события в hub: SSE (/api/events) и WebSocket
// (/ws/tasks). События инкрементальные — содержат id/parent_id/title/status,
// поэтому клиенту не нужно перечачивать всё дерево.
package web

import (
	"fmt"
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

// statusRequest — тело PATCH /api/tasks/{id}/status.
type statusRequest struct {
	Status string `json:"status"`
}

// gitWebhookRequest — payload git/PR-webhook'а: ветка (или полный ref
// refs/heads/…) и состояние pull request'а (OPEN / MERGED / CLOSED).
type gitWebhookRequest struct {
	Branch string `json:"branch"`
	Ref    string `json:"ref"`
	State  string `json:"state"`
}

// tasksTree возвращает дерево задач из кэша; loader'ом служит хранилище.
func (s *Server) tasksTree() (*domain.TaskTree, error) {
	return s.taskCache.GetOrLoad(s.tasks.Tree)
}

// handleTasksTree — GET /api/tasks/tree.
func (s *Server) handleTasksTree(w http.ResponseWriter, r *http.Request) {
	if s.tasks == nil {
		writeError(w, http.StatusNotImplemented, "таск-трекер не настроен")
		return
	}
	tree, err := s.tasksTree()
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
	s.taskCache.Invalidate()
	if err != nil && len(changed) == 0 {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.hub.Publish(Event{
		Type: "tree_synced",
		Data: map[string]any{"changed": changed, "source": "api"},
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
		parsed, err := domain.ParseTaskStatus(string(st.Status))
		if err != nil {
			writeError(w, http.StatusBadRequest, "неизвестный статус: "+string(st.Status))
			return
		}
		st.Status = parsed
	}
	if st.Priority != "" {
		p := domain.Priority(strings.ToLower(string(st.Priority)))
		if !domain.IsValidPriority(p) {
			writeError(w, http.StatusBadRequest, "неизвестный приоритет: "+string(st.Priority))
			return
		}
		st.Priority = p
	}
	if err := s.tasks.CreateStory(st); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.taskCache.Invalidate()
	s.hub.Publish(Event{
		Type: "task_created",
		Data: map[string]any{
			"kind": "story", "id": st.ID, "parent_id": st.ParentID,
			"title": st.Title, "status": string(st.Status), "branch": st.Branch,
		},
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
		parsed, err := domain.ParseTaskStatus(string(f.Status))
		if err != nil {
			writeError(w, http.StatusBadRequest, "неизвестный статус: "+string(f.Status))
			return
		}
		f.Status = parsed
	}
	if f.Priority != "" {
		p := domain.Priority(strings.ToLower(string(f.Priority)))
		if !domain.IsValidPriority(p) {
			writeError(w, http.StatusBadRequest, "неизвестный приоритет: "+string(f.Priority))
			return
		}
		f.Priority = p
	}
	if err := s.tasks.CreateFeature(f); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.taskCache.Invalidate()
	s.hub.Publish(Event{
		Type: "task_created",
		Data: map[string]any{
			"kind": "feature", "id": f.ID, "parent_id": f.ParentID,
			"title": f.Title, "status": string(f.Status),
		},
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": f.ID})
}

// handleTasksPrefix — диспетчер префикса /api/tasks/: точные пути (tree,
// sync, story, feature) зарегистрированы отдельно и ServeMux'ом имеют приоритет.
func (s *Server) handleTasksPrefix(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/tasks/")
	switch {
	case rest == "webhook" && r.Method == http.MethodPost:
		s.handleTasksWebhook(w, r)
	case strings.HasSuffix(rest, "/status") && r.Method == http.MethodPatch:
		id := strings.TrimSuffix(rest, "/status")
		if id == "" || strings.Contains(id, "/") {
			writeError(w, http.StatusNotFound, "неизвестный путь: "+r.URL.Path)
			return
		}
		s.handleTaskStatus(w, r, id)
	default:
		allow := "GET"
		if r.URL.Path != "/api/tasks/webhook" {
			allow = "PATCH"
		}
		w.Header().Set("Allow", allow)
		writeError(w, http.StatusMethodNotAllowed, "метод не поддерживается")
	}
}

// taskRef — найденная в дереве задача для смены статуса.
type taskRef struct {
	kind     string // "story" | "feature"
	id       string
	parentID string
	status   domain.TaskStatus
}

// findTask ищет историю или фичу по ID в дереве.
func findTask(tree *domain.TaskTree, id string) (taskRef, bool) {
	for _, fn := range tree.Features {
		if fn.ID == id {
			st := fn.Status
			if st == "" {
				st = domain.TaskDraft
			}
			return taskRef{kind: "feature", id: fn.ID, parentID: fn.ParentID, status: st}, true
		}
		for _, s := range fn.Stories {
			if s.ID == id {
				st := s.Status
				if st == "" {
					st = domain.TaskDraft
				}
				return taskRef{kind: "story", id: s.ID, parentID: s.ParentID, status: st}, true
			}
		}
	}
	return taskRef{}, false
}

// taskStatusTransitionOK — допустимость перехода статуса задачи. Жизненный
// цикл линейный: draft → in_progress → done; переход на тот же статус
// разрешён (идемпотентность повторных запросов).
func taskStatusTransitionOK(from, to domain.TaskStatus) bool {
	if from == to {
		return true
	}
	rank := map[domain.TaskStatus]int{
		domain.TaskDraft:      0,
		domain.TaskInProgress: 1,
		domain.TaskDone:       2,
	}
	return rank[to] == rank[from]+1
}

// handleTaskStatus — PATCH /api/tasks/{id}/status: смена статуса истории или
// фичи с валидацией перехода (draft → in_progress → done).
func (s *Server) handleTaskStatus(w http.ResponseWriter, r *http.Request, id string) {
	if s.tasks == nil {
		writeError(w, http.StatusNotImplemented, "таск-трекер не настроен")
		return
	}
	var req statusRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	next, err := domain.ParseTaskStatus(req.Status)
	if err != nil {
		writeError(w, http.StatusBadRequest, "неизвестный статус: "+req.Status)
		return
	}
	tree, err := s.tasksTree()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	ref, ok := findTask(tree, id)
	if !ok {
		writeError(w, http.StatusNotFound, "задача "+id+" не найдена")
		return
	}
	if !taskStatusTransitionOK(ref.status, next) {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":     fmt.Sprintf("переход %s → %s не допустим (draft → in_progress → done)", ref.status, next),
			"current":   string(ref.status),
			"requested": string(next),
		})
		return
	}
	if ref.kind == "story" {
		err = s.tasks.SetStoryStatus(id, next)
	} else {
		err = s.tasks.SetFeatureStatus(id, next)
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.taskCache.Invalidate()
	s.hub.Publish(Event{
		Type: "task_updated",
		Data: map[string]any{
			"kind": ref.kind, "id": id, "parent_id": ref.parentID,
			"status": string(next),
		},
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id, "kind": ref.kind, "status": string(next)})
}

// handleTasksWebhook — POST /api/tasks/webhook: автоматическая синхронизация
// статуса при изменении git-ветки (push/PR-событие). Правила те же, что в
// TaskService.SyncStatuses: MERGED → done, OPEN → in_progress (только из
// draft), CLOSED статус не меняет.
func (s *Server) handleTasksWebhook(w http.ResponseWriter, r *http.Request) {
	if s.tasks == nil {
		writeError(w, http.StatusNotImplemented, "таск-трекер не настроен")
		return
	}
	var req gitWebhookRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	branch := strings.TrimSpace(req.Branch)
	if branch == "" {
		branch = strings.TrimPrefix(strings.TrimSpace(req.Ref), "refs/heads/")
	}
	if branch == "" {
		writeError(w, http.StatusBadRequest, "не указана ветка (branch или ref)")
		return
	}
	tree, err := s.tasksTree()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	var story *domain.Story
	for _, fn := range tree.Features {
		for _, st := range fn.Stories {
			if st.Branch == branch {
				story = st
				break
			}
		}
		if story != nil {
			break
		}
	}
	if story == nil {
		writeError(w, http.StatusNotFound, "история для ветки "+branch+" не найдена")
		return
	}

	state := strings.ToUpper(strings.TrimSpace(req.State))
	next := story.Status
	switch state {
	case "MERGED":
		next = domain.TaskDone
	case "OPEN":
		if story.Status == domain.TaskDraft {
			next = domain.TaskInProgress
		}
	}
	changed := false
	if next != story.Status {
		if err := s.tasks.SetStoryStatus(story.ID, next); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		changed = true
	}
	s.taskCache.Invalidate()
	s.hub.Publish(Event{
		Type: "tree_synced",
		Data: map[string]any{"source": "webhook", "branch": branch, "story_id": story.ID, "changed": changed},
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "story_id": story.ID, "branch": branch,
		"state": state, "status": string(next), "changed": changed,
	})
}
