// Интеграционные тесты REST API проектов: CRUD, переключение активного
// проекта, инициализация отсутствующей папки (git init подменяется фейком).
package web

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/app"
	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/storage"
)

// projectsFakeGit — git-инициализатор без настоящего git.
type projectsFakeGit struct{ inited []string }

func (f *projectsFakeGit) Init() error { return nil }

func newProjectsEnv(t *testing.T) (*env, *app.ProjectManager) {
	t.Helper()
	for _, k := range []string{llm.EnvEndpoint, llm.EnvAPIKey, llm.EnvModel, llm.EnvMaxTokens, llm.EnvStreamUsage} {
		t.Setenv(k, "")
	}
	dir := t.TempDir()
	mgr := app.NewProjectManager(storage.NewProjectStore(dir))
	f := &fakeLLM{}
	s, err := New(Options{
		ConfigPath:  filepath.Join(dir, "llm.json"),
		NewProvider: func(llm.Config) llm.LLMProvider { return f },
		Projects:    mgr,
	})
	require.NoError(t, err)
	ts := httptest.NewServer(s)
	t.Cleanup(ts.Close)
	return &env{srv: s, ts: ts, llm: f}, mgr
}

// createProject — POST /api/projects с проверкой ответа.
func createProject(t *testing.T, e *env, name, path string) domain.Project {
	t.Helper()
	r, body := e.do(t, "POST", "/api/projects", `{"name":"`+name+`","repository_path":"`+path+`"}`)
	require.Equal(t, http.StatusOK, r.StatusCode, body)
	var resp struct {
		OK      bool           `json:"ok"`
		Project domain.Project `json:"project"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &resp))
	assert.True(t, resp.OK)
	require.NotEmpty(t, resp.Project.ID)
	return resp.Project
}

func TestProjectsCRUDFlow(t *testing.T) {
	e, _ := newProjectsEnv(t)

	// Пустой список — JSON-массив, не null.
	r, body := e.do(t, "GET", "/api/projects", "")
	require.Equal(t, http.StatusOK, r.StatusCode)
	assert.Equal(t, "[]\n", body)

	p := createProject(t, e, "Workplace", "/tmp/workplace")
	assert.False(t, p.CreatedAt.IsZero(), "created_at проставляется при создании")

	// Список содержит созданный проект.
	_, body = e.do(t, "GET", "/api/projects", "")
	var list []domain.Project
	require.NoError(t, json.Unmarshal([]byte(body), &list))
	require.Len(t, list, 1)
	assert.Equal(t, "Workplace", list[0].Name)

	// Обновление.
	r, body = e.do(t, "PUT", "/api/projects/"+p.ID, `{"name":"Workplace 2","repository_path":"/tmp/wp2","description":"описание"}`)
	require.Equal(t, http.StatusOK, r.StatusCode, body)
	assert.Contains(t, body, `"name":"Workplace 2"`)
	assert.Contains(t, body, `"description":"описание"`)

	// Удаление.
	r, body = e.do(t, "DELETE", "/api/projects/"+p.ID, "")
	require.Equal(t, http.StatusOK, r.StatusCode, body)
	_, body = e.do(t, "GET", "/api/projects", "")
	assert.Equal(t, "[]\n", body)

	// Повторное удаление и обновление — 404.
	r, _ = e.do(t, "DELETE", "/api/projects/"+p.ID, "")
	assert.Equal(t, http.StatusNotFound, r.StatusCode)
	r, _ = e.do(t, "PUT", "/api/projects/"+p.ID, `{"name":"X","repository_path":"/tmp/x"}`)
	assert.Equal(t, http.StatusNotFound, r.StatusCode)
}

func TestProjectsSelectAndState(t *testing.T) {
	e, _ := newProjectsEnv(t)
	repoA, repoB := t.TempDir(), t.TempDir()
	a := createProject(t, e, "A", repoA)
	b := createProject(t, e, "B", repoB)

	r, body := e.do(t, "POST", "/api/projects/"+a.ID+"/select", "{}")
	require.Equal(t, http.StatusOK, r.StatusCode, body)
	assert.Contains(t, body, `"needs_init":false`)
	assert.Contains(t, body, `"is_active":true`)

	// Активный проект виден в /api/state.
	_, body = e.do(t, "GET", "/api/state", "")
	assert.Contains(t, body, `"active_project":{"id":"`+a.ID+`"`)

	// Переключение на B снимает активность с A.
	r, body = e.do(t, "POST", "/api/projects/"+b.ID+"/select", "{}")
	require.Equal(t, http.StatusOK, r.StatusCode, body)
	_, body = e.do(t, "GET", "/api/projects", "")
	var list []domain.Project
	require.NoError(t, json.Unmarshal([]byte(body), &list))
	for _, p := range list {
		assert.Equal(t, p.ID == b.ID, p.IsActive)
	}

	// Несуществующий проект — 404.
	r, _ = e.do(t, "POST", "/api/projects/нет_такого/select", "{}")
	assert.Equal(t, http.StatusNotFound, r.StatusCode)
}

func TestProjectsSelectNeedsInitAndInit(t *testing.T) {
	e, mgr := newProjectsEnv(t)
	g := &projectsFakeGit{}
	mgr.SetGitFactory(func(path string) app.RepoInitializer {
		g.inited = append(g.inited, path)
		return g
	})

	missing := filepath.Join(t.TempDir(), "отсутствует")
	p := createProject(t, e, "Новый", missing)

	// Папки нет — needs_init, проект не активирован.
	r, body := e.do(t, "POST", "/api/projects/"+p.ID+"/select", "{}")
	require.Equal(t, http.StatusOK, r.StatusCode, body)
	assert.Contains(t, body, `"needs_init":true`)
	_, body = e.do(t, "GET", "/api/state", "")
	assert.Contains(t, body, `"active_project":null`)

	// init: папка создаётся, git init вызывается, проект активируется.
	r, body = e.do(t, "POST", "/api/projects/"+p.ID+"/init", "{}")
	require.Equal(t, http.StatusOK, r.StatusCode, body)
	assert.Contains(t, body, `"needs_init":false`)
	assert.Equal(t, []string{missing}, g.inited)
	_, body = e.do(t, "GET", "/api/state", "")
	assert.Contains(t, body, `"active_project":{"id":"`+p.ID+`"`)
}

func TestProjectsValidationAndMethods(t *testing.T) {
	e, _ := newProjectsEnv(t)

	// Пустое название и пустой путь — 400.
	r, _ := e.do(t, "POST", "/api/projects", `{"name":"","repository_path":"/tmp/x"}`)
	assert.Equal(t, http.StatusBadRequest, r.StatusCode)
	r, _ = e.do(t, "POST", "/api/projects", `{"name":"X","repository_path":""}`)
	assert.Equal(t, http.StatusBadRequest, r.StatusCode)

	// Неизвестное поле JSON — 400 (DisallowUnknownFields).
	r, _ = e.do(t, "POST", "/api/projects", `{"name":"X","repository_path":"/tmp/x","unknown":1}`)
	assert.Equal(t, http.StatusBadRequest, r.StatusCode)

	// Неподдерживаемые методы.
	r, _ = e.do(t, "PATCH", "/api/projects", "")
	assert.Equal(t, http.StatusMethodNotAllowed, r.StatusCode)
	p := createProject(t, e, "Методы", t.TempDir())
	r, _ = e.do(t, "GET", "/api/projects/"+p.ID, "")
	assert.Equal(t, http.StatusMethodNotAllowed, r.StatusCode)
	r, _ = e.do(t, "GET", "/api/projects/"+p.ID+"/select", "")
	assert.Equal(t, http.StatusMethodNotAllowed, r.StatusCode)
	r, _ = e.do(t, "POST", "/api/projects/"+p.ID+"/неизвестно", "{}")
	assert.Equal(t, http.StatusNotFound, r.StatusCode)
}

func TestProjectsModeAPI(t *testing.T) {
	e, _ := newProjectsEnv(t)
	repoDir := t.TempDir()

	// Создание без режима — production (обратная совместимость).
	p := createProject(t, e, "Обычный", repoDir)
	assert.Equal(t, domain.ModeProduction, p.Mode)

	// Создание в режиме stalker.
	r, body := e.do(t, "POST", "/api/projects", `{"name":"Лёгкий","repository_path":"`+repoDir+`","mode":"stalker"}`)
	require.Equal(t, http.StatusOK, r.StatusCode, body)
	assert.Contains(t, body, `"mode":"stalker"`)
	var created struct {
		Project domain.Project `json:"project"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))

	// PUT меняет режим; активный проект отдаёт режим в /api/state.
	r, body = e.do(t, "PUT", "/api/projects/"+created.Project.ID, `{"name":"Лёгкий","repository_path":"`+repoDir+`","mode":"production"}`)
	require.Equal(t, http.StatusOK, r.StatusCode, body)
	assert.Contains(t, body, `"mode":"production"`)

	_, err := e.srv.projects.Select(created.Project.ID)
	require.NoError(t, err)
	_, body = e.do(t, "GET", "/api/state", "")
	assert.Contains(t, body, `"mode":"production"`)

	// PUT без режима сохраняет прежний.
	r, body = e.do(t, "PUT", "/api/projects/"+created.Project.ID, `{"name":"Лёгкий 2","repository_path":"`+repoDir+`"}`)
	require.Equal(t, http.StatusOK, r.StatusCode, body)
	assert.Contains(t, body, `"mode":"production"`)
	assert.Contains(t, body, `"name":"Лёгкий 2"`)

	// Неизвестный режим — 400 (и при создании, и при обновлении).
	r, _ = e.do(t, "POST", "/api/projects", `{"name":"X","repository_path":"/tmp/x","mode":"turbo"}`)
	assert.Equal(t, http.StatusBadRequest, r.StatusCode)
	r, _ = e.do(t, "PUT", "/api/projects/"+p.ID, `{"name":"X","repository_path":"/tmp/x","mode":"turbo"}`)
	assert.Equal(t, http.StatusBadRequest, r.StatusCode)
}

// TestProjectsSSEProjectSelected — переключение активного проекта
// публикует SSE-событие project_selected (сохранено из #49).
func TestProjectsSSEProjectSelected(t *testing.T) {
	e, _ := newProjectsEnv(t)
	p := createProject(t, e, "SSE", t.TempDir())

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, e.ts.URL+"/api/events", nil)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	// «: connected» — подписка оформлена, можно переключать проект.
	br := bufio.NewReader(resp.Body)
	line, err := br.ReadString('\n')
	require.NoError(t, err)
	require.Contains(t, line, "connected")

	r, body := e.do(t, "POST", "/api/projects/"+p.ID+"/select", "{}")
	require.Equal(t, http.StatusOK, r.StatusCode, body)

	found := false
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && !found {
		line, err := br.ReadString('\n')
		require.NoError(t, err)
		if strings.HasPrefix(line, "event: project_selected") {
			found = true
		}
	}
	assert.True(t, found, "событие project_selected опубликовано")
}

func TestProjectsNotConfigured(t *testing.T) {
	e := newEnv(t, &fakeLLM{})
	r, _ := e.do(t, "GET", "/api/projects", "")
	assert.Equal(t, http.StatusNotImplemented, r.StatusCode)
	r, _ = e.do(t, "POST", "/api/projects", `{"name":"X","repository_path":"/tmp/x"}`)
	assert.Equal(t, http.StatusNotImplemented, r.StatusCode)
	r, _ = e.do(t, "POST", "/api/projects/любой/select", "{}")
	assert.Equal(t, http.StatusNotImplemented, r.StatusCode)
}
