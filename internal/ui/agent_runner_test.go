package ui

import (
	"context"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/app/agent"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// --- Фейки -------------------------------------------------------------------

// scriptAgentLLM возвращает заранее заготовленные ответы по порядку.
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

// riskyAgentTool — неизвестный политике инструмент: RiskHigh, требует подтверждения.
type riskyAgentTool struct{}

func (riskyAgentTool) Name() string        { return "risky_write" }
func (riskyAgentTool) Description() string { return "тестовый рискованный инструмент" }
func (riskyAgentTool) Parameters() agent.Schema {
	return agent.Schema{Type: "object"}
}
func (riskyAgentTool) Execute(_ context.Context, _ map[string]any) (*agent.ToolResult, error) {
	return &agent.ToolResult{Output: "записано"}, nil
}

// --- Тесты -------------------------------------------------------------------

// collectUntil читает сообщения насоса до predicate или таймаута.
func collectUntil(t *testing.T, pump <-chan tea.Msg, timeout time.Duration, pred func(tea.Msg) bool) []tea.Msg {
	t.Helper()
	var got []tea.Msg
	deadline := time.After(timeout)
	for {
		select {
		case msg, ok := <-pump:
			if !ok {
				return got
			}
			got = append(got, msg)
			if pred(msg) {
				return got
			}
		case <-deadline:
			t.Fatalf("таймаут ожидания сообщения; получено: %d", len(got))
		}
	}
}

// TestAgentRunner_Approve — AGENT-UI-08: модальное окно подтверждения,
// решение Approve и завершение запуска.
func TestAgentRunner_Approve(t *testing.T) {
	llmClient := &scriptAgentLLM{responses: []*llm.Response{
		{ToolCalls: []llm.ToolCall{{ID: "1", Name: "risky_write", Arguments: map[string]any{"path": "a.txt"}}}},
		{Content: "готово"},
	}}
	reg := agent.NewToolRegistry()
	require.NoError(t, reg.Register(riskyAgentTool{}))

	runner := NewAgentRunner(llmClient, reg, agent.AgentConfig{})
	run, err := runner.Start("напиши файл")
	require.NoError(t, err)
	assert.NotEmpty(t, run.ID())

	// Ждём запрос подтверждения.
	msgs := collectUntil(t, run.Pump(), 3*time.Second,
		func(m tea.Msg) bool { _, ok := m.(agentApprovalMsg); return ok })

	var sawToolCall bool
	for _, m := range msgs {
		if _, ok := m.(agentToolCallMsg); ok {
			sawToolCall = true
		}
	}
	assert.True(t, sawToolCall, "должен быть вызов инструмента до подтверждения")

	// Панель показывает модалку.
	panel := NewAgentPanel()
	panel.Begin("напиши файл", run.MaxIterations())
	for _, m := range msgs {
		panel, _ = panel.Update(m)
	}
	require.True(t, panel.ApprovalPending())
	assert.Equal(t, "risky_write", panel.PendingApproval().ToolName)

	// Approve.
	run.Respond(true)
	panel.ResolveApproval()
	assert.False(t, panel.ApprovalPending())

	// Дочитываем до завершения.
	rest := collectUntil(t, run.Pump(), 3*time.Second,
		func(m tea.Msg) bool { _, ok := m.(agentDoneMsg); return ok })
	var done agentDoneMsg
	for _, m := range rest {
		if d, ok := m.(agentDoneMsg); ok {
			done = d
		}
	}
	require.NotNil(t, done.result)
	assert.NoError(t, done.err)
	assert.Equal(t, "готово", done.result.FinalAnswer)
}

// TestAgentRunner_Reject — отклонение операции: агент получает негативный
// observation и продолжает цикл.
func TestAgentRunner_Reject(t *testing.T) {
	llmClient := &scriptAgentLLM{responses: []*llm.Response{
		{ToolCalls: []llm.ToolCall{{ID: "1", Name: "risky_write", Arguments: map[string]any{"path": "a.txt"}}}},
		{Content: "обойдём без инструмента"},
	}}
	reg := agent.NewToolRegistry()
	require.NoError(t, reg.Register(riskyAgentTool{}))

	runner := NewAgentRunner(llmClient, reg, agent.AgentConfig{})
	run, err := runner.Start("задача")
	require.NoError(t, err)

	collectUntil(t, run.Pump(), 3*time.Second,
		func(m tea.Msg) bool { _, ok := m.(agentApprovalMsg); return ok })
	run.Respond(false)

	rest := collectUntil(t, run.Pump(), 3*time.Second,
		func(m tea.Msg) bool { _, ok := m.(agentDoneMsg); return ok })

	var done agentDoneMsg
	for _, m := range rest {
		if d, ok := m.(agentDoneMsg); ok {
			done = d
		}
	}
	require.NotNil(t, done.result)
	assert.Equal(t, "обойдём без инструмента", done.result.FinalAnswer)

	// В шагах записан отказ подтверждения.
	var rejected bool
	for _, s := range done.result.Steps {
		if s.Tool == "risky_write" && s.IsError {
			rejected = true
		}
	}
	assert.True(t, rejected, "отклонённая операция — негативный observation")
}

// TestAgentRunner_Cancel — отмена через context (Ctrl+C).
func TestAgentRunner_Cancel(t *testing.T) {
	runner := NewAgentRunner(&blockingAgentLLM{}, nil, agent.AgentConfig{})
	run, err := runner.Start("долгая задача")
	require.NoError(t, err)

	// Первое сообщение (tool call не приходит — LLM блокируется); ждём done.
	run.Cancel()

	msgs := collectUntil(t, run.Pump(), 3*time.Second,
		func(m tea.Msg) bool { _, ok := m.(agentDoneMsg); return ok })
	var done agentDoneMsg
	for _, m := range msgs {
		if d, ok := m.(agentDoneMsg); ok {
			done = d
		}
	}
	assert.Error(t, done.err)
	assert.ErrorIs(t, done.err, agent.ErrUserCancelled)
}

// blockingAgentLLM блокируется до отмены контекста.
type blockingAgentLLM struct{}

func (b *blockingAgentLLM) ChatWithTools(ctx context.Context, _ []llm.Message, _ []llm.Tool, _ llm.ChatOptions) (*llm.Response, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// TestAgentRunner_Validation — ошибки запуска.
func TestAgentRunner_Validation(t *testing.T) {
	runner := NewAgentRunner(nil, nil, agent.AgentConfig{})
	_, err := runner.Start("задача")
	require.Error(t, err)

	runner = NewAgentRunner(&scriptAgentLLM{responses: []*llm.Response{{Content: "x"}}}, nil, agent.AgentConfig{})
	_, err = runner.Start("   ")
	require.Error(t, err)
}
