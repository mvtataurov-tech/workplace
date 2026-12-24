// Package agent_test тестирует ядро AI-агента: ToolRegistry, ReAct-цикл
// на mock LLM (без реальных API-вызовов), шаблоны промпта и конфигурацию.
package agent_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/app/agent"
	agenttools "github.com/mvtataurov-tech/workplace/internal/app/agent/tools"
	"github.com/mvtataurov-tech/workplace/internal/app/mocks"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// Проверки на этапе компиляции: мок удовлетворяет полному интерфейсу провайдера
// и узкому интерфейсу агента.
var (
	_ llm.LLMProvider   = (*mocks.MockLLMProvider)(nil)
	_ agent.LLMProvider = (*mocks.MockLLMProvider)(nil)
)

// --- Тестовые двойники --------------------------------------------------------

// stubTool — настраиваемый инструмент-заглушка.
type stubTool struct {
	name   string
	schema agent.Schema
	result *agent.ToolResult
	err    error
}

func (s stubTool) Name() string        { return s.name }
func (s stubTool) Description() string { return "Заглушка для тестов" }
func (s stubTool) Parameters() agent.Schema {
	return s.schema
}
func (s stubTool) Execute(ctx context.Context, args map[string]any) (*agent.ToolResult, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.result, nil
}

// toolCall — короткий конструктор вызова инструмента.
func toolCall(id, name string, args map[string]any) llm.ToolCall {
	return llm.ToolCall{ID: id, Name: name, Arguments: args}
}

// completionCalls — tool_call встроенного attempt_completion.
func completionCalls(result string) []llm.ToolCall {
	return []llm.ToolCall{{
		ID:        "done",
		Name:      agent.AttemptCompletionTool,
		Arguments: map[string]any{"result": result},
	}}
}

// newTestAgent собирает агента с реестром из переданных инструментов.
func newTestAgent(t *testing.T, provider agent.LLMProvider, maxIterations int, tools ...agent.Tool) (*agent.Agent, *agent.ToolRegistry) {
	t.Helper()
	reg := agent.NewToolRegistry()
	for _, tool := range tools {
		require.NoError(t, reg.Register(tool))
	}
	// Стабы не входят в defaultToolRisks и считаются RiskHigh — автоподтверждение
	// до critical, чтобы тесты цикла не упирались в fail-closed отклонение.
	pol := agent.DefaultSecurityPolicy()
	pol.AutoApproveRisk = agent.RiskCritical
	a := agent.NewAgent(
		agent.AgentConfig{Model: "test-model", MaxIterations: maxIterations},
		agent.AgentDeps{LLM: provider, Registry: reg, Security: &pol},
	)
	return a, reg
}

// --- ToolRegistry (AGENT-02) ---------------------------------------------------

func TestToolRegistry_RegisterAndGet(t *testing.T) {
	reg := agent.NewToolRegistry()

	require.NoError(t, reg.Register(stubTool{name: "file_read"}))
	require.NoError(t, reg.Register(stubTool{name: "shell_exec"}))

	tool, ok := reg.Get("file_read")
	require.True(t, ok)
	require.Equal(t, "file_read", tool.Name())

	_, ok = reg.Get("missing_tool")
	require.False(t, ok)

	require.Equal(t, 2, reg.Len())

	// List отсортирован по имени (детерминированный порядок).
	list := reg.List()
	require.Len(t, list, 2)
	require.Equal(t, "file_read", list[0].Name())
	require.Equal(t, "shell_exec", list[1].Name())
}

func TestToolRegistry_DuplicateName(t *testing.T) {
	reg := agent.NewToolRegistry()
	require.NoError(t, reg.Register(stubTool{name: "file_read"}))

	// Дубликат имени.
	err := reg.Register(stubTool{name: "file_read"})
	require.ErrorIs(t, err, agent.ErrDuplicateTool)

	// Зарезервированное имя встроенного инструмента.
	err = reg.Register(stubTool{name: agent.AttemptCompletionTool})
	require.ErrorIs(t, err, agent.ErrInvalidToolName)

	// Имя не snake_case.
	err = reg.Register(stubTool{name: "File Read"})
	require.ErrorIs(t, err, agent.ErrInvalidToolName)

	// Пустое имя и nil-инструмент.
	err = reg.Register(stubTool{name: ""})
	require.ErrorIs(t, err, agent.ErrInvalidToolName)
	err = reg.Register(nil)
	require.ErrorIs(t, err, agent.ErrInvalidToolName)

	// Невалидные регистрации не попали в реестр.
	require.Equal(t, 1, reg.Len())
}

func TestToolRegistry_ToOpenAITools(t *testing.T) {
	reg := agent.NewToolRegistry()
	require.NoError(t, reg.Register(stubTool{
		name: "file_read",
		schema: agent.Schema{
			Type: "object",
			Properties: map[string]*agent.Property{
				"path": {Type: "string", Description: "Путь к файлу"},
			},
			Required: []string{"path"},
		},
	}))

	tools := reg.ToOpenAITools()
	require.Len(t, tools, 1)

	tool := tools[0]
	require.Equal(t, "file_read", tool.Name)
	require.Equal(t, "Заглушка для тестов", tool.Description)

	require.Equal(t, "object", tool.Parameters["type"])
	props, ok := tool.Parameters["properties"].(map[string]interface{})
	require.True(t, ok)
	require.Contains(t, props, "path")
	require.Equal(t, []interface{}{"path"}, tool.Parameters["required"])
}

// --- ReAct-цикл (AGENT-10) ------------------------------------------------------

func TestAgent_Run_SimpleTask(t *testing.T) {
	m := &mocks.MockLLMProvider{}
	m.Test(t)
	m.On("ChatWithTools", mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		Return(&llm.Response{ToolCalls: completionCalls("Всё готово")}, nil).Once()

	a, _ := newTestAgent(t, m, 5)
	res, err := a.Run(context.Background(), "Скажи привет")

	require.NoError(t, err)
	require.Equal(t, "Всё готово", res.FinalAnswer)
	require.Equal(t, 1, res.Iterations)
	m.AssertExpectations(t)

	// В список tools при запросе добавлен встроенный attempt_completion.
	toolsArg := m.Calls[0].Arguments.Get(2).([]llm.Tool)
	require.NotEmpty(t, toolsArg)
	require.Equal(t, agent.AttemptCompletionTool, toolsArg[len(toolsArg)-1].Name)
}

func TestAgent_Run_WithToolCalls(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "hello.txt"), []byte("world"), 0o644))

	m := &mocks.MockLLMProvider{}
	m.Test(t)
	// Шаг 1: file_read → шаг 2: file_write → шаг 3: attempt_completion.
	m.On("ChatWithTools", mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		Return(&llm.Response{ToolCalls: []llm.ToolCall{
			toolCall("c1", "file_read", map[string]any{"path": "hello.txt"}),
		}}, nil).Once()
	m.On("ChatWithTools", mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		Return(&llm.Response{ToolCalls: []llm.ToolCall{
			toolCall("c2", "file_write", map[string]any{"path": "out.txt", "content": "done"}),
		}}, nil).Once()
	m.On("ChatWithTools", mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		Return(&llm.Response{ToolCalls: completionCalls("Готово")}, nil).Once()

	a, _ := newTestAgent(t, m, 5,
		agenttools.NewFileReadTool(dir),
		agenttools.NewFileWriteTool(dir),
	)
	res, err := a.Run(context.Background(), "Прочитай hello.txt и сохрани в out.txt")

	require.NoError(t, err)
	require.Equal(t, "Готово", res.FinalAnswer)
	require.Equal(t, 3, res.Iterations)

	// Файл реально записан.
	data, rerr := os.ReadFile(filepath.Join(dir, "out.txt"))
	require.NoError(t, rerr)
	require.Equal(t, "done", string(data))

	// Observation от file_read попал в историю как сообщение role "tool".
	var found bool
	for _, msg := range res.Messages {
		if msg.Role == "tool" && msg.ToolCallID == "c1" {
			require.Contains(t, msg.Content, "world")
			found = true
		}
	}
	require.True(t, found)
	m.AssertExpectations(t)
}

func TestAgent_Run_MaxIterationsReached(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("x"), 0o644))

	m := &mocks.MockLLMProvider{}
	m.Test(t)
	// Модель бесконечно вызывает инструмент — завершения не происходит.
	m.On("ChatWithTools", mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		Return(&llm.Response{ToolCalls: []llm.ToolCall{
			toolCall("c1", "file_read", map[string]any{"path": "a.txt"}),
		}}, nil)

	a, _ := newTestAgent(t, m, 3, agenttools.NewFileReadTool(dir))
	res, err := a.Run(context.Background(), "Зацикливайся")

	require.ErrorIs(t, err, agent.ErrMaxIterationsReached)
	var maxErr *agent.MaxIterationsError
	require.ErrorAs(t, err, &maxErr)
	require.Equal(t, 3, maxErr.Iterations)
	require.Equal(t, 3, res.Iterations)
}

func TestAgent_Run_ContextCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Мок без ожиданий: если Run обратится к LLM — тест упадёт на Called().
	m := &mocks.MockLLMProvider{}
	m.Test(t)

	a, _ := newTestAgent(t, m, 5)
	_, err := a.Run(ctx, "Задача")

	require.ErrorIs(t, err, agent.ErrUserCancelled)
}

func TestAgent_Run_ToolError(t *testing.T) {
	m := &mocks.MockLLMProvider{}
	m.Test(t)
	// Шаг 1: вызов несуществующего инструмента; шаг 2: инструмент с Go-ошибкой;
	// шаг 3: завершение. Ни одна ошибка не прерывает цикл.
	m.On("ChatWithTools", mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		Return(&llm.Response{ToolCalls: []llm.ToolCall{
			toolCall("c1", "ghost_tool", nil),
		}}, nil).Once()
	m.On("ChatWithTools", mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		Return(&llm.Response{ToolCalls: []llm.ToolCall{
			toolCall("c2", "boom", nil),
		}}, nil).Once()
	m.On("ChatWithTools", mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		Return(&llm.Response{ToolCalls: completionCalls("Несмотря на ошибки")}, nil).Once()

	a, _ := newTestAgent(t, m, 5,
		stubTool{name: "boom", err: errors.New("диск сгорел")},
	)
	res, err := a.Run(context.Background(), "Проверь обработку ошибок")

	require.NoError(t, err)
	require.Equal(t, "Несмотря на ошибки", res.FinalAnswer)
	require.Len(t, res.Steps, 2)

	// Шаг 1 — инструмент не найден.
	require.True(t, res.Steps[0].IsError)
	require.Equal(t, "ghost_tool", res.Steps[0].Tool)
	// Шаг 2 — Go-ошибка инструмента нормализована в observation.
	require.True(t, res.Steps[1].IsError)
	require.Contains(t, res.Steps[1].Result, "диск сгорел")
	m.AssertExpectations(t)
}

func TestAgent_Run_TextFinalResponse(t *testing.T) {
	m := &mocks.MockLLMProvider{}
	m.Test(t)
	m.On("ChatWithTools", mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		Return(&llm.Response{Content: "Финальный текст без инструментов"}, nil).Once()

	var thoughts []string
	a := agent.NewAgent(
		agent.AgentConfig{Model: "test-model", MaxIterations: 5},
		agent.AgentDeps{
			LLM: m,
			Registry: func() *agent.ToolRegistry {
				r := agent.NewToolRegistry()
				_ = r.Register(stubTool{name: "noop"})
				return r
			}(),
			Callbacks: agent.AgentCallbacks{
				OnThought: func(_ int, text string) { thoughts = append(thoughts, text) },
			},
		},
	)
	res, err := a.Run(context.Background(), "Просто ответь")

	require.NoError(t, err)
	require.Equal(t, "Финальный текст без инструментов", res.FinalAnswer)
	require.Equal(t, []string{"Финальный текст без инструментов"}, thoughts)
}

// --- Системный промпт (AGENT-11) ------------------------------------------------

func TestAgent_SystemPrompt_TemplateRendering(t *testing.T) {
	reg := agent.NewToolRegistry()
	require.NoError(t, reg.Register(agenttools.NewFileReadTool(".")))
	require.NoError(t, reg.Register(agenttools.NewAskUserTool(nil)))

	out, err := agent.RenderSystemPrompt("", agent.PromptVars{
		ProjectName: "demo-project",
		CurrentDate: "2026-12-23",
		Language:    "ru",
	}, reg)

	require.NoError(t, err)
	// Все плейсхолдеры подставлены.
	require.NotContains(t, out, "{{")
	require.Contains(t, out, "demo-project")
	require.Contains(t, out, "2026-12-23")
	require.Contains(t, out, "AI-ассистент разработчика")
	// Список инструментов сформирован автоматически из реестра.
	require.Contains(t, out, "file_read")
	require.Contains(t, out, "ask_user")
}

func TestAgent_SystemPrompt_DefaultsAndCustomTemplate(t *testing.T) {
	// Пустые переменные заполняются значениями по умолчанию.
	out, err := agent.RenderSystemPrompt("", agent.PromptVars{}, nil)
	require.NoError(t, err)
	require.Contains(t, out, "workplace")

	// Пользовательский шаблон.
	out, err = agent.RenderSystemPrompt(
		"Проект {{project_name}}, язык {{language}}",
		agent.PromptVars{ProjectName: "x", Language: "en"}, nil)
	require.NoError(t, err)
	require.Equal(t, "Проект x, язык en", out)
}

// --- Конфигурация (AGENT-12/config) ----------------------------------------------

func TestLoadAgentConfig_Defaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte(
		"agent:\n  model: qwen2.5-coder\n  max_iterations: 7\n"), 0o644))

	cfg, err := agent.LoadAgentConfig(path)
	require.NoError(t, err)
	require.Equal(t, "qwen2.5-coder", cfg.Model)
	require.Equal(t, 7, cfg.MaxIterations)
	// Остальное — значения по умолчанию.
	require.Equal(t, agent.DefaultMaxTokensPerStep, cfg.MaxTokensPerStep)
	require.InDelta(t, agent.DefaultTemperature, cfg.Temperature, 1e-9)
}

func TestLoadAgentConfig_MissingFile(t *testing.T) {
	_, err := agent.LoadAgentConfig(filepath.Join(t.TempDir(), "nope.yaml"))
	require.Error(t, err)
}
