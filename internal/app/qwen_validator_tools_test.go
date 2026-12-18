// Интеграционные тесты цикла Tool Use в QwenValidator: LLM запрашивает
// реальную проверку кода → Go выполняет инструмент → результат уходит
// модели → финальный вердикт. Плюс unknown tool, лимит раундов и fallback
// на провайдер без ChatWithTools.
package app

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// toolRound — один раунд диалога с моделью.
type toolRound struct {
	content   string
	toolCalls []llm.ToolCall
	err       error
}

// stubToolChat — мок провайдера с Function Calling: выдаёт последовательность
// раундов и запоминает tools/messages последнего запроса.
type stubToolChat struct {
	rounds       []toolRound
	calls        int
	gotTools     []llm.Tool
	lastMessages []llm.Message
}

func (s *stubToolChat) Chat(_ context.Context, _ []llm.Message, _ llm.ChatOptions) (*llm.Response, error) {
	return nil, errors.New("Chat не должен вызываться при включённых инструментах")
}

func (s *stubToolChat) ChatWithTools(_ context.Context, messages []llm.Message, tools []llm.Tool, _ llm.ChatOptions) (*llm.Response, error) {
	s.calls++
	s.gotTools = tools
	s.lastMessages = messages
	if s.calls > len(s.rounds) {
		return nil, fmt.Errorf("лишний раунд #%d", s.calls)
	}
	r := s.rounds[s.calls-1]
	if r.err != nil {
		return nil, r.err
	}
	return &llm.Response{Content: r.content, ToolCalls: r.toolCalls}, nil
}

// brokenMainGo — Go-код с синтаксической ошибкой (не хватает ")" на строке 4).
const brokenMainGo = "package main\n\nfunc main() {\n\tprintln(\"hi\"\n}\n"

// Интеграционный тест полного диалога:
// LLM просит проверить код → Go реально парсит и находит ошибку →
// LLM получает результат и пишет пользователю вердикт.
func TestQwenValidatorToolUseDialogue(t *testing.T) {
	stub := &stubToolChat{rounds: []toolRound{
		// Раунд 1: модель вызывает реальный инструмент.
		{toolCalls: []llm.ToolCall{{
			ID:   "call_1",
			Name: "check_go_syntax",
			Arguments: map[string]interface{}{
				"file_content": brokenMainGo,
			},
		}}},
		// Раунд 2: модель получила ошибку парсера и выносит вердикт.
		{content: `{"stage_passed": false, "validation_score": 35,` +
			` "feedback_for_user": "Я обнаружил синтаксическую ошибку в main.go, пожалуйста, исправь её, прежде чем мы перейдем дальше.",` +
			` "suggested_actions": [{"action_id": "fix_syntax", "label": "Исправить синтаксис"}],` +
			` "next_stage_hint": "Повторная валидация после исправления."}`},
	}}

	v := NewQwenValidator(stub)
	v.SetTools(llm.NewToolRegistry()) // реальный реестр — реальное выполнение

	res, err := v.ValidateStage(context.Background(), domain.StageImplementation,
		`[{"id":"imp_001","title":"main.go","content":"..."}]`, "")
	require.NoError(t, err)

	// Финальный вердикт разобран.
	assert.False(t, res.StagePassed)
	assert.Equal(t, 35, res.ValidationScore)
	assert.Contains(t, res.FeedbackForUser, "синтаксическую ошибку")
	require.Len(t, res.SuggestedActions, 1)
	assert.Equal(t, "fix_syntax", res.SuggestedActions[0].ActionID)

	// Диалог на момент финального запроса: system + user + assistant(tool_calls) + tool(result).
	msgs := stub.lastMessages
	require.Len(t, msgs, 4)

	assert.Equal(t, "assistant", msgs[2].Role)
	require.Len(t, msgs[2].ToolCalls, 1)
	assert.Equal(t, "check_go_syntax", msgs[2].ToolCalls[0].Name)

	assert.Equal(t, "tool", msgs[3].Role)
	assert.Equal(t, "call_1", msgs[3].ToolCallID)
	// Инструмент реально выполнился: результат — ошибка парсера с позицией.
	assert.Contains(t, msgs[3].Content, "Ошибка на строке")

	// Инструменты переданы в запрос, а промпт объясняет их использование.
	require.Len(t, stub.gotTools, 1)
	assert.Equal(t, "check_go_syntax", stub.gotTools[0].Name)
	assert.Contains(t, msgs[0].Content, "ИСПОЛЬЗУЙ ИНСТРУМЕНТЫ ДЛЯ ФАКТИЧЕСКОЙ ПРОВЕРКИ")
	assert.Contains(t, msgs[0].Content, "НЕ ПЫТАЙСЯ УГАДАТЬ СИНТАКСИЧЕСКИЕ ОШИБКИ САМ")

	// Два раунда запросов.
	assert.Equal(t, 2, stub.calls)
}

func TestQwenValidatorUnknownTool(t *testing.T) {
	stub := &stubToolChat{rounds: []toolRound{
		// Модель вызывает несуществующий инструмент.
		{toolCalls: []llm.ToolCall{{ID: "call_x", Name: "no_such_tool"}}},
		// Получила «unknown tool» и всё же вынесла вердикт.
		{content: `{"stage_passed": true, "validation_score": 80, "feedback_for_user": "OK",` +
			` "suggested_actions": [], "next_stage_hint": "Дальше."}`},
	}}

	v := NewQwenValidator(stub)
	v.SetTools(llm.NewToolRegistry())

	res, err := v.ValidateStage(context.Background(), domain.StageEpic, "[]", "")
	require.NoError(t, err)
	assert.True(t, res.StagePassed)

	// Результат unknown-инструмента вернулся модели как сообщение tool.
	msgs := stub.lastMessages
	require.Len(t, msgs, 4)
	assert.Equal(t, "tool", msgs[3].Role)
	assert.Contains(t, msgs[3].Content, `unknown tool "no_such_tool"`)
}

func TestQwenValidatorFallsBackWithoutToolsSupport(t *testing.T) {
	// Провайдер без ChatWithTools (только stubChat) + заданный реестр →
	// валидатор работает обычным текстовым путём.
	v := NewQwenValidator(&stubChat{response: passedJSON})
	v.SetTools(llm.NewToolRegistry())

	res, err := v.ValidateStage(context.Background(), domain.StageEpic, "[]", "")
	require.NoError(t, err)
	assert.Equal(t, 92, res.ValidationScore)
}

func TestQwenValidatorToolRoundsLimit(t *testing.T) {
	// Модель бесконечно вызывает инструменты — цикл обрывается по лимиту.
	call := toolRound{toolCalls: []llm.ToolCall{{ID: "c", Name: "check_go_syntax",
		Arguments: map[string]interface{}{"file_content": validGoContent}}}}
	stub := &stubToolChat{rounds: make([]toolRound, maxToolRounds)}
	for i := range stub.rounds {
		stub.rounds[i] = call
	}

	v := NewQwenValidator(stub)
	v.SetTools(llm.NewToolRegistry())

	_, err := v.ValidateStage(context.Background(), domain.StageEpic, "[]", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "лимит итераций инструментов")
	assert.Equal(t, maxToolRounds, stub.calls)
}

func TestQwenValidatorToolLLMErrorMidLoop(t *testing.T) {
	// Сбой LLM посреди цикла — ошибка с номером раунда.
	stub := &stubToolChat{rounds: []toolRound{
		{toolCalls: []llm.ToolCall{{ID: "c1", Name: "check_go_syntax",
			Arguments: map[string]interface{}{"file_content": validGoContent}}}},
		{err: errors.New("сервер упал")},
	}}

	v := NewQwenValidator(stub)
	v.SetTools(llm.NewToolRegistry())

	_, err := v.ValidateStage(context.Background(), domain.StageEpic, "[]", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "раунд 2")
}

// validGoContent — валидный Go-код для раундов, где инструмент должен
// вернуть "Valid".
const validGoContent = "package main\n\nfunc main() {}\n"
