// Тесты стабильности QwenValidator:
//   - паника стороннего инструмента (ToolFunc из внешнего реестра) не роняет
//     валидатор и всё TUI-приложение, а превращается в строковый результат
//     для модели (executeToolSafe + recover);
//   - extractJSON вырезает ПЕРВЫЙ сбалансированный объект при вложенных
//     скобках, нескольких объектах в ответе и «}» внутри строк.
package app

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// TestQwenValidator_ToolPanicRecovery — инструмент реестра паникует: цикл
// Tool Use превращает панику в сообщение role "tool" для модели, диалог
// продолжается и финальный вердикт разбирается. Тест упал бы паникой без recover.
func TestQwenValidator_ToolPanicRecovery(t *testing.T) {
	stub := &stubToolChat{rounds: []toolRound{
		// Раунд 1: модель вызывает паникующий инструмент.
		{toolCalls: []llm.ToolCall{{ID: "call_p", Name: "boom_tool"}}},
		// Раунд 2: модель получила результат «паника» и выносит вердикт.
		{content: `{"stage_passed": true, "validation_score": 75,` +
			` "feedback_for_user": "OK после паники инструмента",` +
			` "suggested_actions": [], "next_stage_hint": "Дальше."}`},
	}}

	reg := llm.NewToolRegistry()
	reg.Register("boom_tool", "паникующий инструмент стороннего кода",
		map[string]interface{}{},
		func(map[string]interface{}) (string, error) {
			panic("сторонний код упал")
		})

	v := NewQwenValidator(stub)
	v.SetTools(reg)

	res, err := v.ValidateStage(context.Background(), domain.StageEpic, "[]", "")
	require.NoError(t, err, "паника инструмента не роняет валидатор")
	assert.True(t, res.StagePassed)
	assert.Equal(t, 75, res.ValidationScore)

	// Паника стала результатом для модели сообщением role "tool".
	msgs := stub.lastMessages
	require.Len(t, msgs, 4)
	assert.Equal(t, "tool", msgs[3].Role)
	assert.Equal(t, "call_p", msgs[3].ToolCallID)
	assert.Contains(t, msgs[3].Content, `Паника инструмента "boom_tool"`)
	assert.Contains(t, msgs[3].Content, "сторонний код упал")

	// Диалог прошёл оба раунда.
	assert.Equal(t, 2, stub.calls)
}

// --- extractJSON: сбалансированные скобки -----------------------------------

func TestExtractJSON_Nested(t *testing.T) {
	raw := `Вот ответ: {"a": {"b": 1}} и еще текст`
	assert.Equal(t, `{"a": {"b": 1}}`, extractJSON(raw))
}

// TestExtractJSON_MultipleObjects — старый алгоритм (LastIndexByte) склеивал
// все объекты от первой «{» до последней «}» в один невалидный.
func TestExtractJSON_MultipleObjects(t *testing.T) {
	raw := `{"stage_passed": true} пояснение {"extra": 2}`
	assert.Equal(t, `{"stage_passed": true}`, extractJSON(raw))
}

// TestExtractJSON_BraceInsideString — «}» внутри строкового значения не
// закрывает объект раньше времени.
func TestExtractJSON_BraceInsideString(t *testing.T) {
	raw := `текст {"feedback": "закрой } раньше"} хвост`
	assert.Equal(t, `{"feedback": "закрой } раньше"}`, extractJSON(raw))
}

// TestExtractJSON_EscapedQuote — escape-последовательность \" внутри строки
// не закрывает строку и не сбивает подсчёт состояния строк.
func TestExtractJSON_EscapedQuote(t *testing.T) {
	raw := `преамбула {"feedback": "цитата \" внутри"} хвост`
	assert.Equal(t, `{"feedback": "цитата \" внутри"}`, extractJSON(raw))
}

// TestExtractJSON_UnbalancedAndNoObject — незакрытая скобка: best effort
// от первой «{»; объекта нет вовсе — строка возвращается как есть.
func TestExtractJSON_UnbalancedAndNoObject(t *testing.T) {
	assert.Equal(t, `{"a": {"b": 1}`, extractJSON(`обрезали: {"a": {"b": 1}`))
	assert.Equal(t, "просто текст", extractJSON("просто текст"))
}

// TestExtractJSON_MarkdownFence — фолбэк markdown-блока работает как раньше.
func TestExtractJSON_MarkdownFence(t *testing.T) {
	raw := "Вот результат:\n\n```json\n" + passedJSON + "\n```\nНадеюсь, помог!"
	assert.Equal(t, passedJSON, extractJSON(raw))
}

// TestParseValidationResult_NestedInText — сквозная проверка: объект с текстом
// до и после разбирается в вердикт через parseValidationResult.
func TestParseValidationResult_NestedInText(t *testing.T) {
	raw := "Анализирую... {\"stage_passed\": false, \"validation_score\": 40," +
		` "feedback_for_user": "Мало критериев.", "suggested_actions": [],` +
		` "next_stage_hint": "Доработать."} Готово!`

	res, err := parseValidationResult(raw)
	require.NoError(t, err)
	assert.False(t, res.StagePassed)
	assert.Equal(t, 40, res.ValidationScore)
}
