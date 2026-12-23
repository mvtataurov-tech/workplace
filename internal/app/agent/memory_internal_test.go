// Интеграционные тесты системы памяти агента (AGENT-MEM-04…08). Внутренний
// пакет agent: проверяются также unexported buildMessages и лимиты контекста.
package agent

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/app/agent/memory"
	"github.com/mvtataurov-tech/workplace/internal/app/mocks"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// memStubTool — настраиваемый инструмент-заглушка для тестов памяти.
type memStubTool struct {
	name   string
	output string
}

func (s memStubTool) Name() string        { return s.name }
func (s memStubTool) Description() string { return "Заглушка" }
func (s memStubTool) Parameters() Schema  { return Schema{Type: "object"} }
func (s memStubTool) Execute(_ context.Context, _ map[string]any) (*ToolResult, error) {
	return &ToolResult{Output: s.output}, nil
}

// permissiveSecurity — политика со всеми инструментами на автоподтверждении:
// тестовые стабы не входят в defaultToolRisks и считаются RiskHigh.
func permissiveSecurity() *SecurityPolicy {
	pol := DefaultSecurityPolicy()
	pol.AutoApproveRisk = RiskCritical
	return &pol
}

// --- buildMessages (AGENT-MEM-07) ---------------------------------------------------

func TestBuildMessages_FullContext(t *testing.T) {
	ltm, err := memory.NewFileBasedMemory(filepath.Join(t.TempDir(), "mem"), 100)
	require.NoError(t, err)
	require.NoError(t, ltm.Store("stack", "В проекте используется Go 1.21 и фреймворк gin", nil))

	a := NewAgent(
		AgentConfig{Model: "test-model", MaxIterations: 5},
		AgentDeps{
			// Мок без ожиданий: buildMessages не обращается к LLM.
			LLM:      &mocks.MockLLMProvider{},
			LongTerm: ltm,
			ProjectContext: func(_ context.Context, _ string) (string, error) {
				return strings.Repeat("описание структуры проекта. ", 30), nil
			},
		},
	)

	msgs, err := a.buildMessages(context.Background(), "Настрой проект")
	require.NoError(t, err)

	// 1. Системный промпт первым.
	require.Equal(t, "system", msgs[0].Role)
	require.Contains(t, msgs[0].Content, "AI-ассистент разработчика")

	// 2. Блок долгосрочной памяти с релевантным знанием и лимитом токенов.
	var memBlock string
	for _, m := range msgs {
		if strings.Contains(m.Content, "Вспомни из прошлых сессий") {
			memBlock = m.Content
			require.Equal(t, "system", m.Role)
			require.LessOrEqual(t, memory.EstimateTokens(m.Content), a.cfg.Memory.LongTermTokens)
		}
	}
	require.Contains(t, memBlock, "Go 1.21")

	// 3. Контекст проекта отдельным системным сообщением.
	var projFound bool
	for _, m := range msgs {
		if strings.HasPrefix(m.Content, "[Контекст проекта]") {
			projFound = true
			require.Equal(t, "system", m.Role)
			require.LessOrEqual(t, memory.EstimateTokens(m.Content), a.cfg.Memory.ProjectContextTokens)
		}
	}
	require.True(t, projFound)

	// 4. Задача пользователя — последнее сообщение.
	last := msgs[len(msgs)-1]
	require.Equal(t, "user", last.Role)
	require.Equal(t, "Настрой проект", last.Content)
}

func TestBuildMessages_NoMemoryDeps(t *testing.T) {
	a := NewAgent(
		AgentConfig{Model: "test-model"},
		AgentDeps{LLM: &mocks.MockLLMProvider{}},
	)
	msgs, err := a.buildMessages(context.Background(), "Задача")
	require.NoError(t, err)
	// Без памяти и контекста проекта — как раньше: system + user.
	require.Len(t, msgs, 2)
	require.Equal(t, "system", msgs[0].Role)
	require.Equal(t, "user", msgs[1].Role)
}

// --- Автоизвлечение знаний (AGENT-MEM-04) ----------------------------------------------

func TestAutoExtractKnowledge(t *testing.T) {
	ltm, err := memory.NewFileBasedMemory(filepath.Join(t.TempDir(), "mem"), 100)
	require.NoError(t, err)

	m := &mocks.MockLLMProvider{}
	m.Test(t)
	m.On("ChatWithTools", mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		Return(&llm.Response{ToolCalls: []llm.ToolCall{{
			ID:        "done",
			Name:      AttemptCompletionTool,
			Arguments: map[string]any{"result": "Готово"},
		}}}, nil).Once()
	// Анализ сессии после attempt_completion.
	m.On("Chat", mock.Anything, mock.Anything, mock.Anything).
		Return(&llm.Response{Content: "- Проект написан на Go 1.21\n- Для тестов нужен PostgreSQL"}, nil).Once()

	cfg := AgentConfig{Model: "test-model", MaxIterations: 5}
	cfg.Memory.AutoExtract = true

	a := NewAgent(cfg, AgentDeps{
		LLM:       m,
		LongTerm:  ltm,
		SessionID: "session-1",
	})

	res, runErr := a.Run(context.Background(), "Настрой проект")
	require.NoError(t, runErr)
	require.Equal(t, "Готово", res.FinalAnswer)

	entries, lerr := ltm.List()
	require.NoError(t, lerr)
	require.Len(t, entries, 2)

	contents := make([]string, 0, len(entries))
	for _, e := range entries {
		contents = append(contents, e.Content)
		require.True(t, strings.HasPrefix(e.Key, "auto/"), "ключ факта: %s", e.Key)
		require.Equal(t, "auto_extract", e.Metadata["source"])
		require.Equal(t, "session-1", e.Metadata["session_id"])
	}
	require.Contains(t, strings.Join(contents, "\n"), "Go 1.21")
	require.Contains(t, strings.Join(contents, "\n"), "PostgreSQL")
	m.AssertExpectations(t)
}

func TestParseFacts(t *testing.T) {
	// Построчно с маркерами.
	facts := parseFacts("- Факт один\n* Факт два\nФакт три\n\n")
	require.Equal(t, []string{"Факт один", "Факт два", "Факт три"}, facts)

	// JSON-массив строк.
	facts = parseFacts(`["факт A", "факт B"]`)
	require.Equal(t, []string{"факт A", "факт B"}, facts)

	// JSON-массив объектов {"fact": ...}.
	facts = parseFacts(`[{"fact": "факт C"}, {"other": 1}]`)
	require.Equal(t, []string{"факт C"}, facts)

	// Пустой ответ.
	require.Empty(t, parseFacts("   "))
}

// --- Суммаризация вывода инструментов (AGENT-MEM-06) --------------------------------------

func TestToolOutputSummarization(t *testing.T) {
	big := strings.Repeat("строка вывода инструмента ", 400) // ~5000 токенов

	t.Run("длинный вывод суммаризируется", func(t *testing.T) {
		m := &mocks.MockLLMProvider{}
		m.Test(t)
		m.On("ChatWithTools", mock.Anything, mock.Anything, mock.Anything, mock.Anything).
			Return(&llm.Response{ToolCalls: []llm.ToolCall{{
				ID: "c1", Name: "big_tool",
			}}}, nil).Once()
		m.On("ChatWithTools", mock.Anything, mock.Anything, mock.Anything, mock.Anything).
			Return(&llm.Response{ToolCalls: []llm.ToolCall{{
				ID:        "done",
				Name:      AttemptCompletionTool,
				Arguments: map[string]any{"result": "Готово"},
			}}}, nil).Once()
		// Суммаризация вывода big_tool.
		m.On("Chat", mock.Anything, mock.Anything, mock.Anything).
			Return(&llm.Response{Content: "Краткая сводка вывода"}, nil).Once()

		cfg := AgentConfig{Model: "test-model", MaxIterations: 5}
		cfg.Memory.ToolOutputSummarize = memory.ToolOutputSummarizeConfig{
			Enabled: true, ThresholdTokens: 50,
		}

		a := NewAgent(cfg, AgentDeps{LLM: m, Security: permissiveSecurity()})
		_ = a.deps.Registry.Register(memStubTool{name: "big_tool", output: big})

		res, runErr := a.Run(context.Background(), "Большой вывод")
		require.NoError(t, runErr)

		// Observation в истории — суммаризированный.
		var found bool
		for _, msg := range res.Messages {
			if msg.Role == "tool" && msg.ToolCallID == "c1" {
				require.Contains(t, msg.Content, "Краткая сводка вывода")
				require.Contains(t, msg.Content, "Суммаризация вывода big_tool")
				found = true
			}
		}
		require.True(t, found)
		// И в StepLog тоже.
		require.Len(t, res.Steps, 1)
		require.Contains(t, res.Steps[0].Result, "Краткая сводка вывода")
		m.AssertExpectations(t)
	})

	t.Run("file_read — только усечение без суммаризации", func(t *testing.T) {
		m := &mocks.MockLLMProvider{}
		m.Test(t)
		m.On("ChatWithTools", mock.Anything, mock.Anything, mock.Anything, mock.Anything).
			Return(&llm.Response{ToolCalls: []llm.ToolCall{{
				ID: "c1", Name: "file_read",
			}}}, nil).Once()
		m.On("ChatWithTools", mock.Anything, mock.Anything, mock.Anything, mock.Anything).
			Return(&llm.Response{ToolCalls: []llm.ToolCall{{
				ID:        "done",
				Name:      AttemptCompletionTool,
				Arguments: map[string]any{"result": "Готово"},
			}}}, nil).Once()
		// Ожиданий на Chat НЕТ: если суммаризатор дёрнет модель — тест упадёт.

		cfg := AgentConfig{Model: "test-model", MaxIterations: 5}
		cfg.Memory.ToolOutputSummarize = memory.ToolOutputSummarizeConfig{
			Enabled: true, ThresholdTokens: 50,
		}

		a := NewAgent(cfg, AgentDeps{LLM: m, Security: permissiveSecurity()})
		_ = a.deps.Registry.Register(memStubTool{name: "file_read", output: big})

		res, runErr := a.Run(context.Background(), "Чтение файла")
		require.NoError(t, runErr)

		for _, msg := range res.Messages {
			if msg.Role == "tool" && msg.ToolCallID == "c1" {
				// Код не суммаризирован: исходное начало + маркер усечения.
				require.True(t, strings.HasPrefix(msg.Content, "строка вывода инструмента "))
				require.Contains(t, msg.Content, "[обрезано: вывод инструмента]")
				require.NotContains(t, msg.Content, "Суммаризация вывода")
			}
		}
		m.AssertExpectations(t)
	})
}

// --- Краткосрочная память в ReAct-цикле (AGENT-MEM-01) ------------------------------------

func TestAgent_Run_ShortTermMemoryIntegration(t *testing.T) {
	stm := memory.NewShortTermMemory(memory.ShortTermConfig{
		MaxTokens:        200,
		KeepLastMessages: 2,
	}, nil)

	m := &mocks.MockLLMProvider{}
	m.Test(t)
	// Две итерации инструментов, затем завершение.
	for i := 0; i < 2; i++ {
		m.On("ChatWithTools", mock.Anything, mock.Anything, mock.Anything, mock.Anything).
			Return(&llm.Response{ToolCalls: []llm.ToolCall{{
				ID: "c1", Name: "noop",
			}}}, nil).Once()
	}
	m.On("ChatWithTools", mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		Return(&llm.Response{ToolCalls: []llm.ToolCall{{
			ID:        "done",
			Name:      AttemptCompletionTool,
			Arguments: map[string]any{"result": "Готово"},
		}}}, nil).Once()

	a := NewAgent(AgentConfig{Model: "test-model", MaxIterations: 5}, AgentDeps{
		LLM:       m,
		ShortTerm: stm,
		Security:  permissiveSecurity(),
	})
	_ = a.deps.Registry.Register(memStubTool{name: "noop", output: "ок"})

	res, runErr := a.Run(context.Background(), "Длинная задача")
	require.NoError(t, runErr)

	// История зеркалится в краткосрочную память (без суммаризации — всё на месте):
	// assistant+tool ×2 + tool-сообщение завершения.
	require.GreaterOrEqual(t, stm.Len(), 5)
	// Полная история результата не меньше истории памяти.
	require.GreaterOrEqual(t, len(res.Messages), stm.Len())
	m.AssertExpectations(t)
}
