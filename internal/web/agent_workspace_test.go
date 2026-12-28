// Тесты изоляции рабочего пространства агента: stash изменений пользователя,
// ветка agent/wip-*, ревью (accept/discard), откат при отмене и ошибке.
// Git — настоящий (t.TempDir), LLM подменяется scripted-фейком.
package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/app/agent"
	"github.com/mvtataurov-tech/workplace/internal/app/agent/tools"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/git"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// wsGitOut — git-команда в директории проекта (для проверок состояния).
func wsGitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %s: %s", strings.Join(args, " "), out)
	return strings.TrimSpace(string(out))
}

// wsEnv — git-проект с начальным коммитом и сервер с агентом.
type wsEnv struct {
	dir  string
	git  *git.GitManager
	svc  *AgentService
	ts   *httptest.Server
	orig string
}

func newWSEnv(t *testing.T, llmClient agent.LLMProvider) *wsEnv {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git не найден в PATH")
	}
	dir := t.TempDir()
	g := git.NewGitManager(dir)
	require.NoError(t, g.Init())
	require.NoError(t, os.WriteFile(filepath.Join(dir, "base.txt"), []byte("base\n"), 0o644))
	require.NoError(t, g.Commit("init", []string{"base.txt"}))
	orig, err := g.GetCurrentBranch()
	require.NoError(t, err)

	reg := agent.NewToolRegistry()
	require.NoError(t, reg.Register(tools.NewFileWriteTool(dir)))
	svc := NewAgentService(llmClient, reg, agent.AgentConfig{})
	svc.SetWorkDir(dir)
	svc.SetGitManager(g)
	srv, err := New(Options{Agent: svc, ConfigPath: filepath.Join(dir, "llm.json")})
	require.NoError(t, err)
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	return &wsEnv{dir: dir, git: g, svc: svc, ts: ts, orig: orig}
}

// userChanges — незакоммиченные изменения пользователя: tracked-правка
// и untracked-файл.
func (e *wsEnv) userChanges(t *testing.T) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(e.dir, "base.txt"), []byte("user edit\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(e.dir, "user.txt"), []byte("user file\n"), 0o644))
}

// assertUserRestored — изменения пользователя восстановлены, ветка исходная,
// агентских веток и stash не осталось.
func (e *wsEnv) assertUserRestored(t *testing.T) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(e.dir, "base.txt"))
	require.NoError(t, err)
	assert.Equal(t, "user edit\n", string(data))
	data, err = os.ReadFile(filepath.Join(e.dir, "user.txt"))
	require.NoError(t, err)
	assert.Equal(t, "user file\n", string(data))
	branch, err := e.git.GetCurrentBranch()
	require.NoError(t, err)
	assert.Equal(t, e.orig, branch)
	assert.Empty(t, wsGitOut(t, e.dir, "branch", "--list", "agent/wip-*"))
	assert.Empty(t, wsGitOut(t, e.dir, "stash", "list"))
}

// wsWriteResponse — ответ LLM с вызовом file_write.
func wsWriteResponse(path, content string) *llm.Response {
	return &llm.Response{ToolCalls: []llm.ToolCall{{
		ID: "1", Name: "file_write",
		Arguments: map[string]any{"path": path, "content": content},
	}}}
}

// writeThenBlockLLM — первый ответ создаёт файл, последующие блокируются
// до отмены контекста (сценарий отмены после записи файла).
type writeThenBlockLLM struct {
	mu    sync.Mutex
	calls int
}

func (f *writeThenBlockLLM) ChatWithTools(ctx context.Context, _ []llm.Message, _ []llm.Tool, _ llm.ChatOptions) (*llm.Response, error) {
	f.mu.Lock()
	n := f.calls
	f.calls++
	f.mu.Unlock()
	if n == 0 {
		return wsWriteResponse("agent.txt", "agent work"), nil
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

// errorLLM — немедленная ошибка вызова LLM.
type errorLLM struct{}

func (errorLLM) ChatWithTools(context.Context, []llm.Message, []llm.Tool, llm.ChatOptions) (*llm.Response, error) {
	return nil, errors.New("сбой LLM")
}

func TestWorkspaceSuccessAccept(t *testing.T) {
	e := newWSEnv(t, &scriptAgentLLM{responses: []*llm.Response{
		wsWriteResponse("agent.txt", "agent work"),
		{Content: "готово"},
	}})
	e.userChanges(t)

	id := startAgentSession(t, e.ts, "создай agent.txt")
	snap := waitForSessionStatus(t, e.ts, id, "completed")
	assert.Equal(t, true, snap["requires_review"])
	ws, ok := snap["workspace"].(map[string]any)
	require.True(t, ok)
	assert.True(t, strings.HasPrefix(ws["branch"].(string), "agent/wip-"))
	assert.Equal(t, true, ws["stash_saved"])

	// Агентская ветка существует, но рабочая ветка — исходная, дерево чисто:
	// изменения агента закоммичены в wip, изменения пользователя в stash.
	branch, err := e.git.GetCurrentBranch()
	require.NoError(t, err)
	assert.Equal(t, e.orig, branch)
	assert.NotEmpty(t, wsGitOut(t, e.dir, "branch", "--list", "agent/wip-*"))
	assert.NoFileExists(t, filepath.Join(e.dir, "agent.txt"))
	data, _ := os.ReadFile(filepath.Join(e.dir, "base.txt"))
	assert.Equal(t, "base\n", string(data))

	// Принять: merge в исходную ветку + pop stash.
	_, code := postJSONRaw(t, e.ts.URL+"/api/agent/session/"+id+"/accept", "{}")
	require.Equal(t, http.StatusOK, code)
	data, err = os.ReadFile(filepath.Join(e.dir, "agent.txt"))
	require.NoError(t, err)
	assert.Equal(t, "agent work", string(data))
	e.assertUserRestored(t)

	snap = getJSONMap(t, e.ts.URL+"/api/agent/session/"+id)
	assert.Equal(t, false, snap["requires_review"])
	ws = snap["workspace"].(map[string]any)
	assert.Equal(t, "accepted", ws["review_status"])
}

func TestWorkspaceSuccessDiscard(t *testing.T) {
	e := newWSEnv(t, &scriptAgentLLM{responses: []*llm.Response{
		wsWriteResponse("agent.txt", "agent work"),
		{Content: "готово"},
	}})
	e.userChanges(t)

	id := startAgentSession(t, e.ts, "создай agent.txt")
	waitForSessionStatus(t, e.ts, id, "completed")

	_, code := postJSONRaw(t, e.ts.URL+"/api/agent/session/"+id+"/discard", "{}")
	require.Equal(t, http.StatusOK, code)
	assert.NoFileExists(t, filepath.Join(e.dir, "agent.txt"))
	e.assertUserRestored(t)

	snap := getJSONMap(t, e.ts.URL+"/api/agent/session/"+id)
	ws := snap["workspace"].(map[string]any)
	assert.Equal(t, "discarded", ws["review_status"])
}

func TestWorkspaceCancelRollback(t *testing.T) {
	e := newWSEnv(t, &writeThenBlockLLM{})
	e.userChanges(t)

	id := startAgentSession(t, e.ts, "долгая задача с записью файла")

	// Ждём, пока агент создаст файл, затем отменяем.
	require.Eventually(t, func() bool {
		_, err := os.Stat(filepath.Join(e.dir, "agent.txt"))
		return err == nil
	}, 5*time.Second, 20*time.Millisecond, "агент не создал файл")
	_, code := postJSONRaw(t, e.ts.URL+"/api/agent/session/"+id+"/cancel", "{}")
	require.Equal(t, http.StatusOK, code)
	waitForSessionStatus(t, e.ts, id, "cancelled")

	// Файл агента исчез, исходная ветка и stash восстановлены.
	assert.NoFileExists(t, filepath.Join(e.dir, "agent.txt"))
	e.assertUserRestored(t)
}

func TestWorkspaceErrorRollback(t *testing.T) {
	e := newWSEnv(t, errorLLM{})
	e.userChanges(t)

	id := startAgentSession(t, e.ts, "задача со сбоем LLM")
	waitForSessionStatus(t, e.ts, id, "failed")
	e.assertUserRestored(t)
}

func TestWorkspaceMergeConflictKeepsState(t *testing.T) {
	e := newWSEnv(t, &scriptAgentLLM{responses: []*llm.Response{
		wsWriteResponse("base.txt", "agent edit\n"),
		{Content: "готово"},
	}})

	id := startAgentSession(t, e.ts, "измени base.txt")
	waitForSessionStatus(t, e.ts, id, "completed")

	// Пользователь коммитит конфликтующее изменение в исходную ветку,
	// пока сессия ожидает ревью.
	require.NoError(t, os.WriteFile(filepath.Join(e.dir, "base.txt"), []byte("user committed\n"), 0o644))
	require.NoError(t, e.git.Commit("user committed", []string{"base.txt"}))

	_, code := postJSONRaw(t, e.ts.URL+"/api/agent/session/"+id+"/accept", "{}")
	assert.Equal(t, http.StatusConflict, code)

	// Слияние отменено, состояние ревью сохранено, ветка агента на месте.
	data, err := os.ReadFile(filepath.Join(e.dir, "base.txt"))
	require.NoError(t, err)
	assert.Equal(t, "user committed\n", string(data))
	assert.NotEmpty(t, wsGitOut(t, e.dir, "branch", "--list", "agent/wip-*"))
	snap := getJSONMap(t, e.ts.URL+"/api/agent/session/"+id)
	assert.Equal(t, true, snap["requires_review"])

	// Отмена изменений всё ещё доступна.
	_, code = postJSONRaw(t, e.ts.URL+"/api/agent/session/"+id+"/discard", "{}")
	require.Equal(t, http.StatusOK, code)
	assert.Empty(t, wsGitOut(t, e.dir, "branch", "--list", "agent/wip-*"))
}

func TestWorkspaceBusySecondRun(t *testing.T) {
	e := newWSEnv(t, newBlockingAgentLLM())

	id := startAgentSession(t, e.ts, "первая сессия")
	_, code := postJSONRaw(t, e.ts.URL+"/api/agent/run", `{"task":"вторая сессия"}`)
	assert.Equal(t, http.StatusConflict, code)

	_, code = postJSONRaw(t, e.ts.URL+"/api/agent/session/"+id+"/cancel", "{}")
	require.Equal(t, http.StatusOK, code)
	waitForSessionStatus(t, e.ts, id, "cancelled")

	// После отката workspace свободен.
	id2 := startAgentSession(t, e.ts, "вторая сессия после отмены")
	_, code = postJSONRaw(t, e.ts.URL+"/api/agent/session/"+id2+"/cancel", "{}")
	require.Equal(t, http.StatusOK, code)
	waitForSessionStatus(t, e.ts, id2, "cancelled")
}

func TestWorkspaceNonGitDir(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git не найден в PATH")
	}
	dir := t.TempDir() // не git-репозиторий
	reg := agent.NewToolRegistry()
	svc := NewAgentService(&scriptAgentLLM{responses: []*llm.Response{{Content: "готово"}}}, reg, agent.AgentConfig{})
	svc.SetWorkDir(dir)
	svc.SetGitManager(git.NewGitManager(dir))
	srv, err := New(Options{Agent: svc, ConfigPath: filepath.Join(dir, "llm.json")})
	require.NoError(t, err)
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)

	id := startAgentSession(t, ts, "задача вне git")
	snap := waitForSessionStatus(t, ts, id, "completed")
	assert.Nil(t, snap["workspace"], "без git-репозитория изоляция не создаётся")
}

func TestWorkspaceReviewEndpointsGuard(t *testing.T) {
	e := newWSEnv(t, newBlockingAgentLLM())
	id := startAgentSession(t, e.ts, "задача")

	// Ревью недоступно, пока сессия выполняется.
	_, code := postJSONRaw(t, e.ts.URL+"/api/agent/session/"+id+"/accept", "{}")
	assert.Equal(t, http.StatusConflict, code)
	_, code = postJSONRaw(t, e.ts.URL+"/api/agent/session/"+id+"/discard", "{}")
	assert.Equal(t, http.StatusConflict, code)

	// Неверный метод.
	req, err := http.NewRequest(http.MethodGet, e.ts.URL+"/api/agent/session/"+id+"/accept", nil)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, http.StatusMethodNotAllowed, resp.StatusCode)

	_, code = postJSONRaw(t, e.ts.URL+"/api/agent/session/"+id+"/cancel", "{}")
	require.Equal(t, http.StatusOK, code)
	waitForSessionStatus(t, e.ts, id, "cancelled")
}
