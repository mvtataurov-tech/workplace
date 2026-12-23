// Тесты расширенного API таск-трекера: PATCH /api/tasks/{id}/status с
// валидацией переходов, кэш дерева (инвалидация при изменениях) и git-webhook.
// Фейки хранилища/git — из api_test.go.
package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mvtataurov-tech/workplace/internal/app"
	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// newTasksTestServer — сервер с предзаполненным деревом:
// feature_auth → story_login (ветка feature/story_login, draft).
func newTasksTestServer(t *testing.T) (*httptest.Server, *apiFakeTaskStore, *apiFakeTaskGit) {
	t.Helper()
	store := &apiFakeTaskStore{}
	git := &apiFakeTaskGit{prStates: map[string]string{}}
	tsvc := app.NewTaskService(store, git)
	if err := tsvc.CreateFeature(&domain.Feature{ID: "feature_auth", Title: "Авторизация"}); err != nil {
		t.Fatalf("create feature: %v", err)
	}
	if err := tsvc.CreateStory(&domain.Story{ID: "story_login", ParentID: "feature_auth", Title: "Вход"}); err != nil {
		t.Fatalf("create story: %v", err)
	}
	ts := newAPITestServer(t, Options{Tasks: tsvc})
	return ts, store, git
}

func TestTasksAPIStatusPatch(t *testing.T) {
	ts, store, _ := newTasksTestServer(t)
	defer ts.Close()

	// draft → in_progress — допустимый переход.
	resp, data := apiDo(t, ts, "PATCH", "/api/tasks/story_login/status",
		map[string]any{"status": "in_progress"}, apiToken())
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("draft→in_progress: status %d: %s", resp.StatusCode, data)
	}
	st, err := store.LoadStory("story_login")
	if err != nil || st.Status != domain.TaskInProgress {
		t.Fatalf("статус в хранилище: %+v (%v)", st, err)
	}

	// in_progress → draft — откат назад запрещён (409).
	resp, data = apiDo(t, ts, "PATCH", "/api/tasks/story_login/status",
		map[string]any{"status": "draft"}, apiToken())
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("откат назад: status %d, want 409: %s", resp.StatusCode, data)
	}
	var conflict struct {
		Current   string `json:"current"`
		Requested string `json:"requested"`
	}
	_ = json.Unmarshal(data, &conflict)
	if conflict.Current != "in_progress" || conflict.Requested != "draft" {
		t.Fatalf("тело 409: %+v", conflict)
	}

	// in_progress → done — допустимый переход.
	resp, _ = apiDo(t, ts, "PATCH", "/api/tasks/story_login/status",
		map[string]any{"status": "done"}, apiToken())
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("in_progress→done: status %d", resp.StatusCode)
	}

	// done — терминальный статус.
	resp, _ = apiDo(t, ts, "PATCH", "/api/tasks/story_login/status",
		map[string]any{"status": "in_progress"}, apiToken())
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("из done: status %d, want 409", resp.StatusCode)
	}

	// Неизвестная задача — 404.
	resp, _ = apiDo(t, ts, "PATCH", "/api/tasks/story_nope/status",
		map[string]any{"status": "in_progress"}, apiToken())
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("неизвестная задача: status %d, want 404", resp.StatusCode)
	}

	// Неизвестный статус — 400.
	resp, _ = apiDo(t, ts, "PATCH", "/api/tasks/story_login/status",
		map[string]any{"status": "archived"}, apiToken())
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("неизвестный статус: status %d, want 400", resp.StatusCode)
	}

	// Фича: draft → in_progress.
	resp, _ = apiDo(t, ts, "PATCH", "/api/tasks/feature_auth/status",
		map[string]any{"status": "in_progress"}, apiToken())
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("статус фичи: status %d", resp.StatusCode)
	}
	f, err := store.LoadFeature("feature_auth")
	if err != nil || f.Status != domain.TaskInProgress {
		t.Fatalf("статус фичи в хранилище: %+v (%v)", f, err)
	}

	// Метод не из списка — 405.
	resp, _ = apiDo(t, ts, "GET", "/api/tasks/story_login/status", nil, apiToken())
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET на status: status %d, want 405", resp.StatusCode)
	}
}

func TestTasksAPITreeCacheInvalidation(t *testing.T) {
	ts, _, _ := newTasksTestServer(t)
	defer ts.Close()

	// Первый запрос наполняет кэш.
	_, data := apiDo(t, ts, "GET", "/api/tasks/tree", nil, apiToken())
	if !strings.Contains(string(data), "feature_auth") {
		t.Fatalf("дерево: %s", data)
	}

	// Создание истории через API инвалидирует кэш — новое дерево содержит её.
	resp, _ := apiDo(t, ts, "POST", "/api/tasks/story", map[string]any{
		"id": "story_new", "parent_id": "feature_auth", "title": "Новая",
	}, apiToken())
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("создание: status %d", resp.StatusCode)
	}
	_, data = apiDo(t, ts, "GET", "/api/tasks/tree", nil, apiToken())
	if !strings.Contains(string(data), "story_new") {
		t.Fatalf("кэш не инвалидирован: %s", data)
	}

	// Смена статуса тоже инвалидирует.
	_, _ = apiDo(t, ts, "PATCH", "/api/tasks/story_new/status",
		map[string]any{"status": "in_progress"}, apiToken())
	_, data = apiDo(t, ts, "GET", "/api/tasks/tree", nil, apiToken())
	if !strings.Contains(string(data), "in_progress") {
		t.Fatalf("статус не обновился в дереве: %s", data)
	}
}

func TestTasksWebhook(t *testing.T) {
	ts, store, _ := newTasksTestServer(t)
	defer ts.Close()

	// story_login: draft → in_progress.
	_, _ = apiDo(t, ts, "PATCH", "/api/tasks/story_login/status",
		map[string]any{"status": "in_progress"}, apiToken())

	// Webhook: PR смёржен → done (даже без строгой валидации переходов —
	// те же правила, что в SyncStatuses).
	resp, data := apiDo(t, ts, "POST", "/api/tasks/webhook", map[string]any{
		"branch": "feature/story_login", "state": "MERGED",
	}, apiToken())
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("webhook: status %d: %s", resp.StatusCode, data)
	}
	var out struct {
		Changed bool   `json:"changed"`
		Status  string `json:"status"`
	}
	_ = json.Unmarshal(data, &out)
	if !out.Changed || out.Status != "done" {
		t.Fatalf("ответ webhook: %+v", out)
	}
	st, err := store.LoadStory("story_login")
	if err != nil || st.Status != domain.TaskDone {
		t.Fatalf("статус в хранилище: %+v (%v)", st, err)
	}

	// Форма с полным ref.
	resp, _ = apiDo(t, ts, "POST", "/api/tasks/webhook", map[string]any{
		"ref": "refs/heads/feature/story_login", "state": "OPEN",
	}, apiToken())
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("webhook ref: status %d", resp.StatusCode)
	}

	// Ветка без истории — 404.
	resp, _ = apiDo(t, ts, "POST", "/api/tasks/webhook", map[string]any{
		"ref": "refs/heads/feature/ghost", "state": "MERGED",
	}, apiToken())
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("чужая ветка: status %d, want 404", resp.StatusCode)
	}

	// Без ветки — 400.
	resp, _ = apiDo(t, ts, "POST", "/api/tasks/webhook", map[string]any{
		"state": "MERGED",
	}, apiToken())
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("без ветки: status %d, want 400", resp.StatusCode)
	}
}

func TestTasksWSRequiresUpgrade(t *testing.T) {
	ts, _, _ := newTasksTestServer(t)
	defer ts.Close()

	resp, _ := apiDo(t, ts, "GET", "/ws/tasks", nil, apiToken())
	if resp.StatusCode != http.StatusUpgradeRequired {
		t.Fatalf("status %d, want 426", resp.StatusCode)
	}
}
