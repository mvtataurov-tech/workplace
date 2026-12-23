// AGENT-UI-08: тесты веб-API агента (httptest): run, stream (SSE),
// cancel, approve и история сессий.
package web

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/app/agent"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// --- Фейки -------------------------------------------------------------------

// scriptAgentLLM возвращает заготовленные ответы по порядку.
type scriptAgentLLM struct {
	mu        sync.Mutex
	responses []*llm.Response
	calls     int
}

func (f *scriptAgentLLM) ChatWithTools(_ context.Context, _ []llm.Message, _ []llm.Tool, _ llm.ChatOptions) (*llm.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := f.calls
	f.calls++
	if i < len(f.responses) {
		return f.responses[i], nil
	}
	return f.responses[len(f.responses)-1], nil
}

// blockingAgentLLM блокируется до отмены контекста (для теста cancel).
type blockingAgentLLM struct {
	started chan struct{}
	once    sync.Once
}

func newBlockingAgentLLM() *blockingAgentLLM {
	return &blockingAgentLLM{started: make(chan struct{})}
}

func (b *blockingAgentLLM) ChatWithTools(ctx context.Context, _ []llm.Message, _ []llm.Tool, _ llm.ChatOptions) (*llm.Response, error) {
	b.once.Do(func() { close(b.started) })
	<-ctx.Done()
	return nil, ctx.Err()
}

// riskyAgentTool — неизвестный политике инструмент: RiskHigh → подтверждение.
type riskyAgentTool struct{}

func (riskyAgentTool) Name() string        { return "risky_write" }
func (riskyAgentTool) Description() string { return "тестовый рискованный инструмент" }
func (riskyAgentTool) Parameters() agent.Schema {
	return agent.Schema{Type: "object"}
}
func (riskyAgentTool) Execute(_ context.Context, _ map[string]any) (*agent.ToolResult, error) {
	return &agent.ToolResult{Output: "записано"}, nil
}

// --- Хелперы -----------------------------------------------------------------

func newTestAgentServer(t *testing.T, llmClient agent.LLMProvider, withTool bool) *httptest.Server {
	t.Helper()
	var reg *agent.ToolRegistry
	if withTool {
		reg = agent.NewToolRegistry()
		require.NoError(t, reg.Register(riskyAgentTool{}))
	}
	svc := NewAgentService(llmClient, reg, agent.AgentConfig{})
	srv, err := New(Options{Agent: svc})
	require.NoError(t, err)
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	return ts
}

func postJSONRaw(t *testing.T, url, body string) (*http.Response, int) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	t.Cleanup(func() { resp.Body.Close() })
	return resp, resp.StatusCode
}

func getJSONMap(t *testing.T, url string) map[string]any {
	t.Helper()
	resp, err := http.Get(url)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var m map[string]any
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&m))
	return m
}

func waitForSessionStatus(t *testing.T, ts *httptest.Server, id, status string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		snap := getJSONMap(t, ts.URL+"/api/agent/session/"+id)
		if snap["status"] == status {
			return snap
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("сессия %s не достигла статуса %q", id, status)
	return nil
}

// --- Тесты -------------------------------------------------------------------

// TestAgentAPI_Run — AGENT-UI-08: запуск и состояние сессии.
func TestAgentAPI_Run(t *testing.T) {
	llmClient := &scriptAgentLLM{responses: []*llm.Response{
		{Content: "готово", PromptTokens: 7, CompletionTokens: 3},
	}}
	ts := newTestAgentServer(t, llmClient, false)

	// Пустая задача — 400.
	_, code := postJSONRaw(t, ts.URL+"/api/agent/run", `{"task":"  "}`)
	assert.Equal(t, http.StatusBadRequest, code)

	// Запуск.
	resp, code := postJSONRaw(t, ts.URL+"/api/agent/run", `{"task":"проверка"}`)
	require.Equal(t, http.StatusOK, code)
	var body struct {
		SessionID string `json:"session_id"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&body))
	require.NotEmpty(t, body.SessionID)

	// Сессия завершается.
	snap := waitForSessionStatus(t, ts, body.SessionID, "completed")
	assert.Equal(t, float64(10), snap["tokens_used"])
	result, ok := snap["result"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "готово", result["final_answer"])

	// История содержит сессию.
	resp2, err := http.Get(ts.URL + "/api/agent/sessions")
	require.NoError(t, err)
	defer resp2.Body.Close()
	var list []AgentSessionSummary
	require.NoError(t, json.NewDecoder(resp2.Body).Decode(&list))
	require.Len(t, list, 1)
	assert.Equal(t, body.SessionID, list[0].ID)
}

// TestAgentAPI_Stream — AGENT-UI-08: SSE-стрим событий.
func TestAgentAPI_Stream(t *testing.T) {
	llmClient := &scriptAgentLLM{responses: []*llm.Response{
		{ToolCalls: []llm.ToolCall{{ID: "1", Name: "risky_write", Arguments: map[string]any{"path": "a.txt"}}}},
		{Content: "готово"},
	}}
	ts := newTestAgentServer(t, llmClient, true)

	resp, code := postJSONRaw(t, ts.URL+"/api/agent/run", `{"task":"задача"}`)
	require.Equal(t, http.StatusOK, code)
	var body struct {
		SessionID string `json:"session_id"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&body))

	// Подключаемся к стриму и читаем до терминального события.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		ts.URL+"/api/agent/session/"+body.SessionID+"/stream", nil)
	require.NoError(t, err)
	streamResp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer streamResp.Body.Close()
	assert.Equal(t, "text/event-stream", streamResp.Header.Get("Content-Type"))

	var events []string
	scanner := bufio.NewScanner(streamResp.Body)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "event: ") {
			ev := strings.TrimPrefix(line, "event: ")
			events = append(events, ev)
		}
		if strings.HasPrefix(line, "event: completed") ||
			strings.HasPrefix(line, "event: error") ||
			strings.HasPrefix(line, "event: cancelled") {
			break
		}
	}
	require.NoError(t, scanner.Err())

	assert.Contains(t, events, "tool_call")
	assert.Contains(t, events, "approval_required")
	assert.Contains(t, events, "tool_result")
	assert.Contains(t, events, "completed")
}

// TestAgentAPI_Cancel — AGENT-UI-08: отмена выполнения.
func TestAgentAPI_Cancel(t *testing.T) {
	blocker := newBlockingAgentLLM()
	ts := newTestAgentServer(t, blocker, false)

	resp, code := postJSONRaw(t, ts.URL+"/api/agent/run", `{"task":"долгая задача"}`)
	require.Equal(t, http.StatusOK, code)
	var body struct {
		SessionID string `json:"session_id"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&body))

	// Ждём, пока агент дойдёт до LLM.
	select {
	case <-blocker.started:
	case <-time.After(3 * time.Second):
		t.Fatal("агент не дошёл до вызова LLM")
	}

	_, code = postJSONRaw(t, ts.URL+"/api/agent/session/"+body.SessionID+"/cancel", "{}")
	require.Equal(t, http.StatusOK, code)

	waitForSessionStatus(t, ts, body.SessionID, "cancelled")

	// Повторная отмена — 409.
	_, code = postJSONRaw(t, ts.URL+"/api/agent/session/"+body.SessionID+"/cancel", "{}")
	assert.Equal(t, http.StatusConflict, code)
}

// TestAgentAPI_Approve — AGENT-UI-08: подтверждение операции через REST.
func TestAgentAPI_Approve(t *testing.T) {
	llmClient := &scriptAgentLLM{responses: []*llm.Response{
		{ToolCalls: []llm.ToolCall{{ID: "1", Name: "risky_write", Arguments: map[string]any{"path": "a.txt"}}}},
		{Content: "готово"},
	}}
	ts := newTestAgentServer(t, llmClient, true)

	resp, code := postJSONRaw(t, ts.URL+"/api/agent/run", `{"task":"задача с риском"}`)
	require.Equal(t, http.StatusOK, code)
	var body struct {
		SessionID string `json:"session_id"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&body))

	// Ждём ожидающего подтверждения в снапшоте.
	deadline := time.Now().Add(5 * time.Second)
	var approval map[string]any
	for time.Now().Before(deadline) && approval == nil {
		snap := getJSONMap(t, ts.URL+"/api/agent/session/"+body.SessionID)
		if a, ok := snap["approval"].(map[string]any); ok {
			approval = a
		}
		time.Sleep(20 * time.Millisecond)
	}
	require.NotNil(t, approval, "подтверждение не появилось в снапшоте")
	assert.Equal(t, "risky_write", approval["tool"])
	assert.Equal(t, "high", approval["risk"])

	// Approve.
	_, code = postJSONRaw(t, ts.URL+"/api/agent/session/"+body.SessionID+"/approve",
		`{"approved":true}`)
	require.Equal(t, http.StatusOK, code)

	waitForSessionStatus(t, ts, body.SessionID, "completed")

	// Подтверждения больше нет — 409.
	_, code = postJSONRaw(t, ts.URL+"/api/agent/session/"+body.SessionID+"/approve",
		`{"approved":true}`)
	assert.Equal(t, http.StatusConflict, code)
}

// TestAgentAPI_SessionNotFound — 404 для неизвестной сессии.
func TestAgentAPI_SessionNotFound(t *testing.T) {
	ts := newTestAgentServer(t, &scriptAgentLLM{responses: []*llm.Response{{Content: "x"}}}, false)

	resp, err := http.Get(ts.URL + "/api/agent/session/aaaaaaaaaaaaaaaa/snapshot")
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusNotFound, resp.StatusCode)

	// Чтение тела стрима несуществующей сессии — тоже 404.
	resp2, err := http.Get(ts.URL + "/api/agent/session/aaaaaaaaaaaaaaaa/stream")
	require.NoError(t, err)
	defer resp2.Body.Close()
	body, _ := io.ReadAll(resp2.Body)
	assert.Equal(t, http.StatusNotFound, resp2.StatusCode)
	assert.Contains(t, string(body), "не найдена")
}
