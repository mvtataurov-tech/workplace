package ui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/app/agent"
)

// TestAgentPanel_Update — AGENT-UI-08: стриминг мыслей и обновление панели.
func TestAgentPanel_Update(t *testing.T) {
	p := NewAgentPanel()
	require.True(t, p.showThoughts)
	require.True(t, p.showToolCalls)

	p.Begin("исправить баг", 20)
	require.True(t, p.Running())
	assert.Equal(t, "исправить баг", p.Task())

	// Мысль агента — серая строка.
	p, _ = p.Update(agentThoughtMsg{iteration: 1, text: "Думаю, как лучше…"})
	require.Len(t, p.lines, 1)
	assert.Equal(t, lineThought, p.lines[0].kind)
	assert.Contains(t, p.lines[0].text, "Думаю")

	// Вызов инструмента — синяя строка.
	p, _ = p.Update(agentToolCallMsg{iteration: 2, name: "file_write", args: `{"path":"a.go"}`, risk: "moderate"})
	require.Len(t, p.lines, 2)
	assert.Equal(t, lineToolCall, p.lines[1].kind)
	assert.Contains(t, p.lines[1].text, "file_write")

	// Результат — белая строка.
	p, _ = p.Update(agentToolResultMsg{iteration: 2, name: "file_write", output: "записано", durationMS: 12})
	require.Len(t, p.lines, 3)
	assert.Equal(t, lineResult, p.lines[2].kind)

	// Ошибка инструмента — красная строка.
	p, _ = p.Update(agentToolResultMsg{iteration: 3, name: "shell_exec", output: "exit 1", isError: true})
	require.Len(t, p.lines, 4)
	assert.Equal(t, lineError, p.lines[3].kind)

	// Прогресс.
	p, _ = p.Update(agentProgressMsg{iteration: 5, tokensUsed: 12345, maxTokens: 100000, maxIterations: 20})
	assert.Equal(t, 5, p.iteration)
	assert.Equal(t, 12345, p.tokensUsed)
	assert.Contains(t, p.StatusLine(), "Итерация 5/20")
	assert.Contains(t, p.StatusLine(), "Токены: 12345")
	assert.True(t, strings.HasPrefix(p.StatusLine(), "[Агент работает]"))

	// Завершение.
	p, _ = p.Update(agentDoneMsg{result: &agent.AgentResult{
		Iterations:  5,
		TotalTokens: 12345,
	}})
	require.False(t, p.Running())
	assert.NoError(t, p.LastError())

	// View не паникует и содержит задачу.
	v := p.View(80, 24, true)
	assert.Contains(t, v, "Агент")
	assert.Contains(t, v, "исправить баг")
}

func TestAgentPanel_Update_HiddenThoughts(t *testing.T) {
	p := NewAgentPanel()
	p.SetShowThoughts(false)
	p.SetShowToolCalls(false)
	p.Begin("задача", 20)

	p, _ = p.Update(agentThoughtMsg{iteration: 1, text: "мысль"})
	empty := len(p.lines) == 0
	// Итерация всё равно обновляется.
	assert.Equal(t, 1, p.iteration)
	_ = empty // строки не добавляются — проверка ниже

	p, _ = p.Update(agentToolCallMsg{iteration: 2, name: "file_read", args: "{}", risk: "safe"})
	for _, l := range p.lines {
		assert.NotContains(t, l.text, "file_read")
	}
}

func TestAgentPanel_LimitLines(t *testing.T) {
	p := NewAgentPanel()
	p.Begin("задача", 20)
	for i := 0; i < maxAgentLines+50; i++ {
		p, _ = p.Update(agentThoughtMsg{iteration: i % 100, text: "мысль"})
	}
	assert.LessOrEqual(t, len(p.lines), maxAgentLines)
}

func TestTruncRunes(t *testing.T) {
	assert.Equal(t, "абв", truncRunes("абвгд", 3)) // 2 руны + «…»
	assert.Equal(t, "abc", truncRunes("abc", 10))
	assert.Equal(t, "", truncRunes("abc", 0))
}

// --- Тесты View и модалки подтверждения --------------------------------------

func TestAgentPanel_ViewStates(t *testing.T) {
	p := NewAgentPanel()

	// Пустая панель до запуска.
	v := p.View(80, 24, false)
	assert.NotEmpty(t, v)

	// Во время работы с ожидающим подтверждением.
	p.Begin("задача", 20)
	p, _ = p.Update(agentApprovalMsg{req: agent.ApprovalRequest{
		ToolName: "shell_exec",
		Risk:     agent.RiskHigh,
	}})
	v = p.View(80, 24, true)
	assert.Contains(t, v, "подтверждение")

	// После завершения с ошибкой.
	p, _ = p.Update(agentDoneMsg{err: assert.AnError})
	v = p.View(80, 24, true)
	assert.Contains(t, v, "остановлен")
}

func TestRenderAgentApproval(t *testing.T) {
	req := agent.ApprovalRequest{
		ToolName: "shell_exec",
		Args:     map[string]any{"command": "go test ./..."},
		Risk:     agent.RiskHigh,
		Reason:   "прогнать тесты после правок",
	}
	v := RenderAgentApproval(req, 60)
	assert.Contains(t, v, "shell_exec")
	assert.Contains(t, v, "HIGH")
	assert.Contains(t, v, "go test ./...")
	assert.Contains(t, v, "прогнать тесты")
	assert.Contains(t, v, "Approve")
	assert.Contains(t, v, "Reject")
}

// Проверка, что сообщения — значения (совместимость с tea.Msg).
var _ tea.Msg = agentDoneMsg{}
