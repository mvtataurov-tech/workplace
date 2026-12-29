//go:build integration

// Интеграционные тесты переключения воркспейсов (критерии приемки):
//   - активная сборка обрывается при переключении (context canceled →
//     статус cancelled);
//   - активный стрим агента обрывается при переключении (сессия завершается
//     с ошибкой контекста, а не висит до ответа LLM);
//   - данные UI (дерево задач) после переключения — из нового проекта;
//   - многократные переключения не оставляют горутин (утечки; heap-профиль —
//     pprof через -debug-addr).
package integration

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/app"
	"github.com/mvtataurov-tech/workplace/internal/app/agent"
	"github.com/mvtataurov-tech/workplace/internal/app/agent/tools"
	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/git"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/shell"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/storage"
	"github.com/mvtataurov-tech/workplace/internal/web"
)

// wsDeps — менеджер воркспейсов поверх двух директорий-проектов с настоящими
// хранилищами.
func wsDeps(t *testing.T, dirA string) (*app.WorkspaceManager, *git.GitManager,
	*storage.FileStore, *storage.TaskStore) {
	t.Helper()
	gm := git.NewGitManager(dirA)
	artifacts := storage.NewFileStore(filepath.Join(dirA, storage.DefaultDir))
	taskStore := storage.NewTaskStore(filepath.Join(dirA, storage.DefaultDir))
	wm := app.NewWorkspaceManager(dirA, app.WorkspaceDeps{
		Git: gm, Artifacts: artifacts, TaskStore: taskStore,
	})
	return wm, gm, artifacts, taskStore
}

func wsNewServer(t *testing.T, opts web.Options) *httptest.Server {
	t.Helper()
	srv, err := web.New(opts)
	require.NoError(t, err)
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	return ts
}

func wsPostJSON(t *testing.T, ts *httptest.Server, path string, body any) (int, map[string]any) {
	t.Helper()
	data, err := json.Marshal(body)
	require.NoError(t, err)
	resp, err := http.Post(ts.URL+path, "application/json", strings.NewReader(string(data)))
	require.NoError(t, err)
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func wsGetJSON(t *testing.T, ts *httptest.Server, path string) map[string]any {
	t.Helper()
	resp, err := http.Get(ts.URL + path)
	require.NoError(t, err)
	defer resp.Body.Close()
	var out map[string]any
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&out))
	return out
}

// wsSwitch — POST /api/v1/workspace/switch с проверкой 200.
func wsSwitch(t *testing.T, ts *httptest.Server, dir string) {
	t.Helper()
	status, body := wsPostJSON(t, ts, "/api/v1/workspace/switch", map[string]string{"path": dir})
	require.Equal(t, http.StatusOK, status, "переключение: %v", body)
}

// TestWorkspaceSwitchCancelsBuild — критерий приемки: активная сборка
// корректно обрывается при переключении (context canceled → cancelled).
func TestWorkspaceSwitchCancelsBuild(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("команда sleep — unix-оболочка")
	}
	requireTool(t, "sh")

	dirA, dirB := t.TempDir(), t.TempDir()
	wm, _, _, _ := wsDeps(t, dirA)

	ts := wsNewServer(t, web.Options{
		ConfigPath: filepath.Join(t.TempDir(), "llm.json"),
		Shell:      shell.NewShellRunner(),
		Workspace:  wm,
	})

	status, body := wsPostJSON(t, ts, "/api/build/start", map[string]string{"command": "sleep 60"})
	require.Equal(t, http.StatusOK, status, "запуск сборки: %v", body)

	// Сборка действительно пошла.
	require.Eventually(t, func() bool {
		return wsGetJSON(t, ts, "/api/build/status")["running"] == true
	}, 10*time.Second, 50*time.Millisecond, "сборка не запустилась")

	wsSwitch(t, ts, dirB)

	// Сборка оборвана переключением: статус cancelled (context canceled).
	require.Eventually(t, func() bool {
		st := wsGetJSON(t, ts, "/api/build/status")
		if st["running"] == true {
			return false
		}
		last, _ := st["last"].(map[string]any)
		return last != nil && last["status"] == "cancelled"
	}, 15*time.Second, 100*time.Millisecond, "сборка не отменена переключением")

	assert.Equal(t, dirB, wm.Dir())
}

// TestWorkspaceSwitchCancelsAgentStream — критерий приемки: активный стрим
// агента обрывается при переключении с ошибкой контекста.
func TestWorkspaceSwitchCancelsAgentStream(t *testing.T) {
	dirA, dirB := t.TempDir(), t.TempDir()
	wm, _, _, _ := wsDeps(t, dirA)

	// LLM отвечает медленно: к моменту переключения сессия ждёт ответ модели.
	llmSrv := newAgentLLM(t, 3*time.Second,
		completion("Готово."),
	)
	client := llm.NewLLMClient(llm.Config{
		Endpoint: llmSrv.URL + "/v1",
		APIKey:   "test-key",
		Model:    "agent-model",
		Retry:    fastRetry(2),
	})
	reg := agent.NewToolRegistry()
	require.NoError(t, tools.RegisterAll(reg,
		tools.NewFileWriteTool(dirA),
		tools.NewFileReadTool(dirA),
	))
	svc := web.NewAgentService(client, reg, agent.AgentConfig{})
	svc.SetWorkDir(dirA)
	svc.SetWorkspace(wm)

	ts := wsNewServer(t, web.Options{
		ConfigPath: filepath.Join(t.TempDir(), "llm.json"),
		Agent:      svc,
		Workspace:  wm,
	})

	id := awsRun(t, ts, "создай файл и ответь")

	// Сессия выполняется (ждёт медленный ответ LLM).
	require.Eventually(t, func() bool {
		snap := wsGetJSON(t, ts, "/api/agent/session/"+id)
		return snap["status"] == "running"
	}, 10*time.Second, 50*time.Millisecond, "сессия не перешла в running")

	wsSwitch(t, ts, dirB)

	// Сессия оборвана переключением: терминальный статус с ошибкой контекста.
	var snap map[string]any
	require.Eventually(t, func() bool {
		snap = wsGetJSON(t, ts, "/api/agent/session/"+id)
		return snap["status"] == "failed" || snap["status"] == "cancelled"
	}, 15*time.Second, 100*time.Millisecond,
		"сессия агента не завершилась после переключения (стрим не оборван)")

	if errMsg, _ := snap["error"].(string); errMsg != "" {
		assert.True(t, strings.Contains(errMsg, "context") || strings.Contains(errMsg, "canceled") ||
			strings.Contains(errMsg, "cancelled"),
			"ошибка сессии — обрыв контекста, получено: %q", errMsg)
	}
}

// TestWorkspaceSwitchProjectDataAndLeaks — критерии приемки: данные нового
// проекта видны через API после переключения; 20 переключений не оставляют
// горутин.
func TestWorkspaceSwitchProjectDataAndLeaks(t *testing.T) {
	dirA, dirB := t.TempDir(), t.TempDir()
	wm, gm, _, taskStore := wsDeps(t, dirA)

	// Данные проектов: фичи в .workplace каждой директории.
	require.NoError(t, taskStore.SaveFeature(&domain.Feature{ID: "feat-a", Title: "Фича A"}))
	require.NoError(t, storage.NewTaskStore(filepath.Join(dirB, storage.DefaultDir)).
		SaveFeature(&domain.Feature{ID: "feat-b", Title: "Фича B"}))

	taskSvc := app.NewTaskService(taskStore, gm)
	ts := wsNewServer(t, web.Options{
		ConfigPath: filepath.Join(t.TempDir(), "llm.json"),
		Tasks:      taskSvc,
		Workspace:  wm,
	})

	treeJSON := func() string {
		resp, err := http.Get(ts.URL + "/api/tasks/tree")
		require.NoError(t, err)
		defer resp.Body.Close()
		var buf strings.Builder
		_, _ = copyFrom(resp.Body, &buf)
		return buf.String()
	}

	assert.Contains(t, treeJSON(), "feat-a")

	wsSwitch(t, ts, dirB)

	body := treeJSON()
	assert.Contains(t, body, "feat-b", "дерево задач — нового проекта")
	assert.NotContains(t, body, "feat-a", "данные старого проекта исчезли")

	// Утечки горутин: 20 переключений туда-обратно.
	time.Sleep(200 * time.Millisecond)
	baseline := runtime.NumGoroutine()
	for i := range 20 {
		dir := dirB
		if i%2 == 0 {
			dir = dirA
		}
		wsSwitch(t, ts, dir)
	}
	time.Sleep(500 * time.Millisecond)
	after := runtime.NumGoroutine()
	assert.LessOrEqual(t, after, baseline+5,
		"после 20 переключений горутин не должно накапливаться (было %d, стало %d)", baseline, after)
}

func copyFrom(src interface{ Read([]byte) (int, error) }, dst *strings.Builder) (int, error) {
	buf := make([]byte, 4096)
	total := 0
	for {
		n, err := src.Read(buf)
		if n > 0 {
			dst.Write(buf[:n])
			total += n
		}
		if err != nil {
			return total, err
		}
	}
}
