// HTTP-тесты REST API проектов: CRUD через /api/projects*, выбор активного
// проекта и SSE-событие project_selected подписчикам hub'а.
package web

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/storage"
)

func newProjectsEnv(t *testing.T) (*Server, *httptest.Server, storage.ProjectStore) {
	t.Helper()
	for _, k := range []string{llm.EnvEndpoint, llm.EnvAPIKey, llm.EnvModel, llm.EnvMaxTokens, llm.EnvStreamUsage} {
		t.Setenv(k, "")
	}
	dir := t.TempDir()
	store := storage.NewJSONProjectStore(dir)
	s, err := New(Options{
		ConfigPath:  filepath.Join(dir, "llm.json"),
		NewProvider: func(llm.Config) llm.LLMProvider { return &fakeLLM{} },
		Projects:    store,
	})
	require.NoError(t, err)
	ts := httptest.NewServer(s)
	t.Cleanup(ts.Close)
	return s, ts, store
}

// doProjectJSON выполняет запрос с JSON-телом (сервер требует
// Content-Type: application/json на изменяющих методах).
func doProjectJSON(t *testing.T, ts *httptest.Server, method, path, body string) (*http.Response, string) {
	t.Helper()
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, ts.URL+path, rdr)
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	resp, err := ts.Client().Do(req)
	require.NoError(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })
	data, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp, string(data)
}

func TestProjectsAPIListCreateUpdateDelete(t *testing.T) {
	_, ts, store := newProjectsEnv(t)

	// Пустой список.
	r, body := doProjectJSON(t, ts, "GET", "/api/projects", "")
	require.Equal(t, http.StatusOK, r.StatusCode, body)
	var list struct {
		Projects []*domain.Project `json:"projects"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &list))
	assert.Empty(t, list.Projects)

	// Создание.
	r, body = doProjectJSON(t, ts, "POST", "/api/projects",
		`{"id":"p-1","name":"Первый","repository_path":"/repo/one"}`)
	require.Equal(t, http.StatusOK, r.StatusCode, body)
	assert.Contains(t, body, `"ok":true`)

	r, _ = doProjectJSON(t, ts, "POST", "/api/projects",
		`{"id":"p-2","name":"Второй","description":"описание"}`)
	require.Equal(t, http.StatusOK, r.StatusCode)

	// Дубликат ID → 409.
	r, body = doProjectJSON(t, ts, "POST", "/api/projects",
		`{"id":"p-1","name":"Другой"}`)
	assert.Equal(t, http.StatusConflict, r.StatusCode, body)

	// Пустое имя → 400 (валидация домена).
	r, _ = doProjectJSON(t, ts, "POST", "/api/projects", `{"id":"p-3","name":"  "}`)
	assert.Equal(t, http.StatusBadRequest, r.StatusCode)

	// Список: два проекта, отсортированы по ID.
	_, body = doProjectJSON(t, ts, "GET", "/api/projects", "")
	require.NoError(t, json.Unmarshal([]byte(body), &list))
	require.Len(t, list.Projects, 2)
	assert.Equal(t, "p-1", list.Projects[0].ID)
	assert.Equal(t, "p-2", list.Projects[1].ID)

	// Обновление: ID берётся из пути.
	r, body = doProjectJSON(t, ts, "PUT", "/api/projects/p-1",
		`{"id":"игнорируется","name":"Переименованный","description":"d"}`)
	require.Equal(t, http.StatusOK, r.StatusCode, body)

	_, body = doProjectJSON(t, ts, "GET", "/api/projects", "")
	require.NoError(t, json.Unmarshal([]byte(body), &list))
	assert.Equal(t, "Переименованный", list.Projects[0].Name)
	assert.Equal(t, "d", list.Projects[0].Description)

	// Удаление.
	r, body = doProjectJSON(t, ts, "DELETE", "/api/projects/p-2", "")
	require.Equal(t, http.StatusOK, r.StatusCode, body)

	_, body = doProjectJSON(t, ts, "GET", "/api/projects", "")
	require.NoError(t, json.Unmarshal([]byte(body), &list))
	require.Len(t, list.Projects, 1)

	// Неизвестный ID → 404.
	r, _ = doProjectJSON(t, ts, "PUT", "/api/projects/p-404", `{"name":"Призрак"}`)
	assert.Equal(t, http.StatusNotFound, r.StatusCode)
	r, _ = doProjectJSON(t, ts, "DELETE", "/api/projects/p-404", "")
	assert.Equal(t, http.StatusNotFound, r.StatusCode)

	// Состояние хранилища совпадает с API.
	projects, err := store.GetAll()
	require.NoError(t, err)
	require.Len(t, projects, 1)
	assert.Equal(t, "p-1", projects[0].ID)
}

func TestProjectsAPISelect(t *testing.T) {
	_, ts, store := newProjectsEnv(t)

	for _, id := range []string{"p-1", "p-2"} {
		r, body := doProjectJSON(t, ts, "POST", "/api/projects",
			`{"id":"`+id+`","name":"Проект `+id+`"}`)
		require.Equal(t, http.StatusOK, r.StatusCode, body)
	}

	r, body := doProjectJSON(t, ts, "POST", "/api/projects/p-2/select", "")
	require.Equal(t, http.StatusOK, r.StatusCode, body)
	assert.Contains(t, body, `"ok":true`)
	assert.Contains(t, body, `"id":"p-2"`)

	projects, err := store.GetAll()
	require.NoError(t, err)
	for _, p := range projects {
		assert.Equal(t, p.ID == "p-2", p.IsActive, "проект %s", p.ID)
	}

	// Неизвестный ID → 404.
	r, _ = doProjectJSON(t, ts, "POST", "/api/projects/p-404/select", "")
	assert.Equal(t, http.StatusNotFound, r.StatusCode)

	// GET на select — 405.
	r, _ = doProjectJSON(t, ts, "GET", "/api/projects/p-1/select", "")
	assert.Equal(t, http.StatusMethodNotAllowed, r.StatusCode)
}

func TestProjectsAPISelectPublishesSSEEvent(t *testing.T) {
	s, ts, _ := newProjectsEnv(t)

	r, body := doProjectJSON(t, ts, "POST", "/api/projects",
		`{"id":"p-1","name":"Первый"}`)
	require.Equal(t, http.StatusOK, r.StatusCode, body)

	// Подписчик до запроса: событие project_selected должно прийти в hub.
	ch, unsub := s.hub.Subscribe(nil)
	defer unsub()

	r, _ = doProjectJSON(t, ts, "POST", "/api/projects/p-1/select", "")
	require.Equal(t, http.StatusOK, r.StatusCode)

	select {
	case ev, open := <-ch:
		require.True(t, open, "канал закрыт до события")
		assert.Equal(t, "project_selected", ev.Type)
		data, ok := ev.Data.(map[string]any)
		require.True(t, ok, "Data должен быть map[string]any, получили %T", ev.Data)
		assert.Equal(t, "p-1", data["id"])
	case <-time.After(2 * time.Second):
		t.Fatal("событие project_selected не пришло в hub")
	}
}

func TestProjectsAPIWithoutStoreReturns501(t *testing.T) {
	for _, k := range []string{llm.EnvEndpoint, llm.EnvAPIKey, llm.EnvModel, llm.EnvMaxTokens, llm.EnvStreamUsage} {
		t.Setenv(k, "")
	}
	s, err := New(Options{
		ConfigPath:  filepath.Join(t.TempDir(), "llm.json"),
		NewProvider: func(llm.Config) llm.LLMProvider { return &fakeLLM{} },
	})
	require.NoError(t, err)
	ts := httptest.NewServer(s)
	t.Cleanup(ts.Close)

	r, body := doProjectJSON(t, ts, "GET", "/api/projects", "")
	assert.Equal(t, http.StatusNotImplemented, r.StatusCode, body)
}
