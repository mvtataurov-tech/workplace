// Тесты REST API воркспейсов: /api/v1/workspace/current|switch. Данные
// проектов — настоящие хранилища задач в двух временных директориях:
// после переключения дерево задач и /api/state отражают новый проект.
package web

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/app"
	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/git"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/storage"
)

// newWorkspaceEnv — сервер с таск-трекером и (опционально) менеджером
// воркспейсов поверх двух временных директорий-проектов.
func newWorkspaceEnv(t *testing.T, withManager bool) (*env, *app.WorkspaceManager, string, string) {
	t.Helper()
	for _, k := range []string{llm.EnvEndpoint, llm.EnvAPIKey, llm.EnvModel, llm.EnvMaxTokens, llm.EnvStreamUsage} {
		t.Setenv(k, "")
	}
	dirA, dirB := t.TempDir(), t.TempDir()
	gm := git.NewGitManager(dirA)
	artifacts := storage.NewFileStore(filepath.Join(dirA, storage.DefaultDir))
	taskStore := storage.NewTaskStore(filepath.Join(dirA, storage.DefaultDir))

	var wm *app.WorkspaceManager
	if withManager {
		wm = app.NewWorkspaceManager(dirA, app.WorkspaceDeps{
			Git: gm, Artifacts: artifacts, TaskStore: taskStore,
		})
	}
	taskSvc := app.NewTaskService(taskStore, gm)

	f := &fakeLLM{}
	s, err := New(Options{
		ConfigPath:  filepath.Join(t.TempDir(), "llm.json"),
		NewProvider: func(llm.Config) llm.LLMProvider { return f },
		Tasks:       taskSvc,
		Workspace:   wm,
	})
	require.NoError(t, err)
	ts := httptest.NewServer(s)
	t.Cleanup(ts.Close)
	return &env{srv: s, ts: ts, llm: f}, wm, dirA, dirB
}

// seedFeature — фича в хранилище задач проекта (данные для проверки
// переключения дерева).
func seedFeature(t *testing.T, store *storage.TaskStore, id, title string) {
	t.Helper()
	require.NoError(t, store.SaveFeature(&domain.Feature{ID: id, Title: title}))
}

func TestWorkspaceNotConfigured(t *testing.T) {
	e, _, _, _ := newWorkspaceEnv(t, false)

	r, body := e.do(t, "GET", "/api/v1/workspace/current", "")
	assert.Equal(t, http.StatusNotImplemented, r.StatusCode, body)
	r, body = e.do(t, "POST", "/api/v1/workspace/switch", `{"path":"/tmp"}`)
	assert.Equal(t, http.StatusNotImplemented, r.StatusCode, body)
}

func TestWorkspaceCurrentAndSwitch(t *testing.T) {
	e, wm, dirA, dirB := newWorkspaceEnv(t, true)

	// Начальный каталог.
	r, body := e.do(t, "GET", "/api/v1/workspace/current", "")
	require.Equal(t, http.StatusOK, r.StatusCode, body)
	assert.Contains(t, body, `"dir":"`+strings.ReplaceAll(dirA, `/`, `\\/`)+`"`)

	// Переключение на проект B.
	r, body = e.do(t, "POST", "/api/v1/workspace/switch",
		`{"path":"`+strings.ReplaceAll(dirB, `/`, `\\/`)+`"}`)
	require.Equal(t, http.StatusOK, r.StatusCode, body)
	assert.Contains(t, body, `"ok":true`)
	assert.Contains(t, body, strings.ReplaceAll(dirB, `/`, `\\/`))

	// Состояние обновилось: текущий каталог и /api/state.
	r, _ = e.do(t, "GET", "/api/v1/workspace/current", "")
	assert.Equal(t, dirB, wm.Dir())
	r, body = e.do(t, "GET", "/api/state", "")
	require.Equal(t, http.StatusOK, r.StatusCode, body)
	assert.Contains(t, body, strings.ReplaceAll(dirB, `/`, `\\/`),
		"workspace_dir в /api/state отражает новый воркспейс")
}

// Критерий приемки: UI-данные (дерево задач) после переключения — из нового
// проекта; кэш дерева инвалидирован слушателем OnSwitch.
func TestWorkspaceSwitchShowsNewProjectData(t *testing.T) {
	e, wm, dirA, dirB := newWorkspaceEnv(t, true)
	taskStore := wm.TaskStore()

	seedFeature(t, taskStore, "feat-a", "Фича проекта A")
	// Фичи проекта B: отдельное хранилище пишет в .workplace директории B;
	// после переключения общее хранилище читает оттуда же.
	seedFeature(t, storage.NewTaskStore(filepath.Join(dirB, storage.DefaultDir)), "feat-b", "Фича проекта B")

	_, body := e.do(t, "GET", "/api/tasks/tree", "")
	assert.Contains(t, body, "feat-a")
	assert.NotContains(t, body, "feat-b")

	r, body := e.do(t, "POST", "/api/v1/workspace/switch",
		`{"path":"`+strings.ReplaceAll(dirB, `/`, `\\/`)+`"}`)
	require.Equal(t, http.StatusOK, r.StatusCode, body)

	_, body = e.do(t, "GET", "/api/tasks/tree", "")
	assert.Contains(t, body, "feat-b", "дерево задач — нового проекта")
	assert.NotContains(t, body, "feat-a", "данные старого проекта исчезли")

	// Сервисы перепривязаны к новому пути.
	assert.Equal(t, dirB, wm.Git().Path())
	assert.Equal(t, filepath.Join(dirB, storage.DefaultDir), wm.Artifacts().Dir())
	assert.Equal(t, filepath.Join(dirB, storage.DefaultDir), taskStore.Dir())
}

func TestWorkspaceSwitchValidation(t *testing.T) {
	e, _, dirA, _ := newWorkspaceEnv(t, true)

	file := filepath.Join(t.TempDir(), "file.txt")
	require.NoError(t, writeFileWS(t, file, "x"))

	cases := []struct{ name, body, want string }{
		{"пустой path", `{"path":""}`, "пустой path"},
		{"не существует", `{"path":"` + strings.ReplaceAll(filepath.Join(dirA, "нет"), `/`, `\\/`) + `"}`, "не существует"},
		{"не директория", `{"path":"` + strings.ReplaceAll(file, `/`, `\\/`) + `"}`, "не директория"},
		{"неизвестное поле", `{"path":"` + strings.ReplaceAll(dirA, `/`, `\\/`) + `","extra":1}`, "некорректный JSON"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r, body := e.do(t, "POST", "/api/v1/workspace/switch", c.body)
			assert.Equal(t, http.StatusBadRequest, r.StatusCode, body)
			assert.Contains(t, body, c.want)
		})
	}

	// Метод не поддерживается.
	r, _ := e.do(t, "GET", "/api/v1/workspace/switch", "")
	assert.Equal(t, http.StatusMethodNotAllowed, r.StatusCode)
	r, _ = e.do(t, "POST", "/api/v1/workspace/current", `{}`)
	assert.Equal(t, http.StatusMethodNotAllowed, r.StatusCode)
}

func writeFileWS(t *testing.T, path, content string) error {
	t.Helper()
	return writeFileHelper(path, []byte(content))
}
