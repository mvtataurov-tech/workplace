// Тесты режима проекта в агент-сервисе: «Сталкер» опускает порог
// автоподтверждения до RiskSafe (чтение — авто, запись — с подтверждением),
// «Производственный процесс» сохраняет политику по умолчанию.
package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/app/agent"
	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// modeStubTool — заглушка инструмента с настоящим именем: риск
// классифицируется по имени (file_read — safe, file_write — moderate).
type modeStubTool struct{ name string }

func (t modeStubTool) Name() string { return t.name }
func (t modeStubTool) Description() string {
	return "заглушка для теста режимов"
}
func (t modeStubTool) Parameters() agent.Schema { return agent.Schema{Type: "object"} }
func (t modeStubTool) Execute(_ context.Context, _ map[string]any) (*agent.ToolResult, error) {
	return &agent.ToolResult{Output: "ok"}, nil
}

// newModeAgentServer — сервер с агентом: сценарий file_read → file_write →
// финальный ответ; режим проекта задаётся провайдером ("" — без провайдера).
func newModeAgentServer(t *testing.T, mode domain.ProjectMode) *httptest.Server {
	t.Helper()
	llmClient := &scriptAgentLLM{responses: []*llm.Response{
		{ToolCalls: []llm.ToolCall{{ID: "1", Name: "file_read", Arguments: map[string]any{"path": "x.go"}}}},
		{ToolCalls: []llm.ToolCall{{ID: "2", Name: "file_write", Arguments: map[string]any{"path": "x.go", "content": "x"}}}},
		{Content: "готово", PromptTokens: 5, CompletionTokens: 2},
	}}
	reg := agent.NewToolRegistry()
	require.NoError(t, reg.Register(modeStubTool{name: "file_read"}))
	require.NoError(t, reg.Register(modeStubTool{name: "file_write"}))
	svc := NewAgentService(llmClient, reg, agent.AgentConfig{})
	if mode != "" {
		svc.SetProjectModeProvider(func() domain.ProjectMode { return mode })
	}
	srv, err := New(Options{Agent: svc})
	require.NoError(t, err)
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	return ts
}

func TestAgentStalkerRequiresWriteApproval(t *testing.T) {
	ts := newModeAgentServer(t, domain.ModeStalker)
	id := startAgentSession(t, ts, "проверка режима")

	// file_read (safe) выполняется авто; file_write (moderate) в «Сталкере»
	// требует подтверждения — сессия останавливается на approval.
	var snap map[string]any
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		snap = getJSONMap(t, ts.URL+"/api/agent/session/"+id)
		if snap["approval"] != nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	require.NotNil(t, snap["approval"], "file_write должен запросить подтверждение в режиме Сталкер")
	ap := snap["approval"].(map[string]any)
	assert.Equal(t, "file_write", ap["tool"])
	assert.Equal(t, "moderate", ap["risk"])

	// Подтверждение пользователем — сессия завершается.
	resp, code := postJSONRaw(t, ts.URL+"/api/agent/session/"+id+"/approve", `{"approved":true}`)
	require.Equal(t, http.StatusOK, code)
	_ = resp
	waitForSessionStatus(t, ts, id, agent.SessionStatusCompleted)
}

func TestAgentProductionAutoApprovesWrite(t *testing.T) {
	// Политика по умолчанию (AutoApproveRisk=moderate): file_write
	// выполняется без запроса подтверждения.
	ts := newModeAgentServer(t, domain.ModeProduction)
	id := startAgentSession(t, ts, "проверка режима")
	snap := waitForSessionStatus(t, ts, id, agent.SessionStatusCompleted)
	assert.Nil(t, snap["approval"])
}
