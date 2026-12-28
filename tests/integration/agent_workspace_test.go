//go:build integration

// Интеграционные тесты изоляции рабочего пространства агента: настоящий
// git-проект, настоящий LLM-клиент к scripted httptest-серверу, запуск
// через веб-API (POST /api/agent/run). Проверяется полный цикл:
// stash изменений пользователя → ветка agent/wip-* → откат при отмене
// (файл агента исчезает, ветка и stash восстановлены) и ревью
// (accept = merge + pop stash, discard = удаление ветки + pop stash).
package integration

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/app/agent"
	"github.com/mvtataurov-tech/workplace/internal/app/agent/tools"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
	"github.com/mvtataurov-tech/workplace/internal/web"
)

// agentWSEnv — git-проект + веб-сервер с агентом и изоляцией workspace.
type agentWSEnv struct {
	proj *project
	ts   *httptest.Server
	orig string
}

func newAgentWSEnv(t *testing.T, delay time.Duration, steps ...scriptedStep) *agentWSEnv {
	t.Helper()
	requireTool(t, "git")
	p := newProject(t)
	srv := newAgentLLM(t, delay, steps...)
	client := llm.NewLLMClient(llm.Config{
		Endpoint: srv.URL + "/v1",
		APIKey:   "test-key",
		Model:    "agent-model",
		Retry:    fastRetry(2),
	})
	reg := agent.NewToolRegistry()
	require.NoError(t, tools.RegisterAll(reg,
		tools.NewFileWriteTool(p.Dir),
		tools.NewFileReadTool(p.Dir),
	))
	svc := web.NewAgentService(client, reg, agent.AgentConfig{})
	svc.SetWorkDir(p.Dir)
	svc.SetGitManager(p.Git)
	srvWeb, err := web.New(web.Options{Agent: svc, ConfigPath: filepath.Join(p.Dir, "llm.json")})
	require.NoError(t, err)
	ts := httptest.NewServer(srvWeb)
	t.Cleanup(ts.Close)
	orig, err := p.Git.GetCurrentBranch()
	require.NoError(t, err)
	return &agentWSEnv{proj: p, ts: ts, orig: orig}
}

// userChanges — незакоммиченные изменения пользователя поверх начального
// коммита: правка tracked-файла и untracked-файл.
func (e *agentWSEnv) userChanges(t *testing.T) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(e.proj.Dir, "README.md"), []byte("# user edit\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(e.proj.Dir, "notes.txt"), []byte("user notes\n"), 0o644))
}

// assertRestored — исходная ветка активна, изменения пользователя на месте,
// агентских веток и stash не осталось.
func (e *agentWSEnv) assertRestored(t *testing.T) {
	t.Helper()
	branch, err := e.proj.Git.GetCurrentBranch()
	require.NoError(t, err)
	assert.Equal(t, e.orig, branch, "исходная ветка восстановлена")

	data, err := os.ReadFile(filepath.Join(e.proj.Dir, "README.md"))
	require.NoError(t, err)
	assert.Equal(t, "# user edit\n", string(data), "tracked-правка пользователя восстановлена")
	data, err = os.ReadFile(filepath.Join(e.proj.Dir, "notes.txt"))
	require.NoError(t, err)
	assert.Equal(t, "user notes\n", string(data), "untracked-файл пользователя восстановлен")

	assert.Empty(t, gitOut(t, e.proj.Dir, "stash", "list"), "stash восстановлен и пуст")
	assert.Empty(t, gitOut(t, e.proj.Dir, "branch", "--list", "agent/wip-*"), "агентская ветка удалена")
}

func awsRun(t *testing.T, ts *httptest.Server, task string) string {
	t.Helper()
	resp, err := http.Post(ts.URL+"/api/agent/run", "application/json",
		strings.NewReader(`{"task":"`+task+`"}`))
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var body struct {
		SessionID string `json:"session_id"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&body))
	require.NotEmpty(t, body.SessionID)
	return body.SessionID
}

func awsPost(t *testing.T, ts *httptest.Server, path, body string, wantStatus int) {
	t.Helper()
	resp, err := http.Post(ts.URL+path, "application/json", strings.NewReader(body))
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, wantStatus, resp.StatusCode, path)
}

func awsWaitStatus(t *testing.T, ts *httptest.Server, id, status string) map[string]any {
	t.Helper()
	var snap map[string]any
	require.Eventually(t, func() bool {
		resp, err := http.Get(ts.URL + "/api/agent/session/" + id)
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return false
		}
		if err := json.NewDecoder(resp.Body).Decode(&snap); err != nil {
			return false
		}
		return snap["status"] == status
	}, 15*time.Second, 25*time.Millisecond, "сессия %s не достигла статуса %q", id, status)
	return snap
}

// TestAgentWorkspaceIsolation — критерий приемки: запуск агента, создание
// файла, отмена задачи → файл исчез, исходная ветка и stash восстановлены.
func TestAgentWorkspaceIsolation(t *testing.T) {
	// Задержка LLM даёт окно между созданием файла и завершением сессии.
	env := newAgentWSEnv(t, 300*time.Millisecond,
		scriptedStep{ToolCalls: []scriptedCall{
			call("file_write", map[string]any{"path": "agent-file.txt", "content": "agent was here"}),
		}},
		completion("Файл создан.", "agent-file.txt"),
	)
	env.userChanges(t)

	id := awsRun(t, env.ts, "создай agent-file.txt")

	// Ждём, пока агент создаст файл, и отменяем задачу.
	require.Eventually(t, func() bool {
		_, err := os.Stat(filepath.Join(env.proj.Dir, "agent-file.txt"))
		return err == nil
	}, 15*time.Second, 10*time.Millisecond, "агент не создал файл")
	awsPost(t, env.ts, "/api/agent/session/"+id+"/cancel", "{}", http.StatusOK)
	awsWaitStatus(t, env.ts, id, "cancelled")

	// Файл агента исчез, исходная ветка и stash восстановлены.
	assert.NoFileExists(t, filepath.Join(env.proj.Dir, "agent-file.txt"))
	env.assertRestored(t)
}

// TestAgentWorkspaceReview — успешное завершение: RequiresReview,
// accept (merge + pop stash) и discard (удаление ветки + pop stash).
func TestAgentWorkspaceReview(t *testing.T) {
	steps := []scriptedStep{
		{ToolCalls: []scriptedCall{
			call("file_write", map[string]any{"path": "agent-file.txt", "content": "agent work"}),
		}},
		completion("Файл создан.", "agent-file.txt"),
	}

	t.Run("accept", func(t *testing.T) {
		env := newAgentWSEnv(t, 0, steps...)
		env.userChanges(t)
		id := awsRun(t, env.ts, "создай agent-file.txt")

		snap := awsWaitStatus(t, env.ts, id, "completed")
		assert.Equal(t, true, snap["requires_review"])
		ws, ok := snap["workspace"].(map[string]any)
		require.True(t, ok)
		assert.True(t, strings.HasPrefix(ws["branch"].(string), "agent/wip-"))
		assert.Equal(t, true, ws["stash_saved"])

		// До решения: исходная ветка активна, файла агента в дереве нет.
		branch, err := env.proj.Git.GetCurrentBranch()
		require.NoError(t, err)
		assert.Equal(t, env.orig, branch)
		assert.NoFileExists(t, filepath.Join(env.proj.Dir, "agent-file.txt"))

		awsPost(t, env.ts, "/api/agent/session/"+id+"/accept", "{}", http.StatusOK)

		// Изменения агента влиты в исходную ветку, stash пользователя восстановлен.
		data, err := os.ReadFile(filepath.Join(env.proj.Dir, "agent-file.txt"))
		require.NoError(t, err)
		assert.Equal(t, "agent work", string(data))
		env.assertRestored(t)
	})

	t.Run("discard", func(t *testing.T) {
		env := newAgentWSEnv(t, 0, steps...)
		env.userChanges(t)
		id := awsRun(t, env.ts, "создай agent-file.txt")
		awsWaitStatus(t, env.ts, id, "completed")

		awsPost(t, env.ts, "/api/agent/session/"+id+"/discard", "{}", http.StatusOK)

		assert.NoFileExists(t, filepath.Join(env.proj.Dir, "agent-file.txt"))
		env.assertRestored(t)
	})
}
