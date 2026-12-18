// Тесты реестра инструментов и инструмента check_go_syntax, а также
// построения запроса с инструментами (buildRequest).
package llm

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	validGo  = "package main\n\nfunc main() {}\n"
	brokenGo = "package main\n\nfunc main() {\n\tprintln(\"hi\"\n}\n" // не хватает ")"
)

// --- Инструмент check_go_syntax ---------------------------------------------------

func TestCheckGoSyntax(t *testing.T) {
	// Валидный код.
	out, err := checkGoSyntax(map[string]interface{}{"file_content": validGo})
	require.NoError(t, err)
	assert.Equal(t, "Valid", out)

	// Битый код: ошибка парсера — это УСПЕШНЫЙ результат (строка для LLM).
	out, err = checkGoSyntax(map[string]interface{}{"file_content": brokenGo})
	require.NoError(t, err, "синтаксическая ошибка — не сбой инструмента")
	assert.Contains(t, out, "Ошибка на строке", "ошибка парсера содержит позицию")

	// Нет аргумента.
	_, err = checkGoSyntax(map[string]interface{}{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "file_content")

	// Аргумент не строка.
	_, err = checkGoSyntax(map[string]interface{}{"file_content": 42})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ожидается строка")
}

// --- Реестр инструментов -------------------------------------------------------------

func TestToolRegistryBuiltin(t *testing.T) {
	r := NewToolRegistry()

	tools := r.Tools()
	require.Len(t, tools, 1)
	assert.Equal(t, "check_go_syntax", tools[0].Name)
	assert.NotEmpty(t, tools[0].Description)

	// JSON Schema параметров присутствует и описывает file_content.
	props, ok := tools[0].Parameters["properties"].(map[string]interface{})
	require.True(t, ok)
	assert.Contains(t, props, "file_content")

	out, err := r.Execute("check_go_syntax", map[string]interface{}{"file_content": validGo})
	require.NoError(t, err)
	assert.Equal(t, "Valid", out)
}

func TestToolRegistryUnknownTool(t *testing.T) {
	r := NewToolRegistry()

	_, err := r.Execute("no_such_tool", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `unknown tool "no_such_tool"`)
	assert.Contains(t, err.Error(), "check_go_syntax", "в ошибке — список доступных инструментов")
}

func TestToolRegistryRegisterCustom(t *testing.T) {
	r := NewToolRegistry()
	r.Register("echo", "возвращает msg", map[string]interface{}{"type": "object"},
		func(args map[string]interface{}) (string, error) {
			s, _ := args["msg"].(string)
			return s, nil
		})

	assert.Equal(t, []string{"check_go_syntax", "echo"}, r.Names(), "порядок регистрации сохранён")

	out, err := r.Execute("echo", map[string]interface{}{"msg": "привет"})
	require.NoError(t, err)
	assert.Equal(t, "привет", out)
}

// --- Построение запроса с инструментами ----------------------------------------------

func TestBuildRequestWithTools(t *testing.T) {
	c := &LLMClient{}

	messages := []Message{
		{Role: "user", Content: "проверь код"},
		{Role: "assistant", Content: "",
			ToolCalls: []ToolCall{{ID: "call_1", Name: "check_go_syntax",
				Arguments: map[string]interface{}{"file_content": "package main"}}}},
		{Role: "tool", ToolCallID: "call_1", Content: "Valid"},
	}
	opts := ChatOptions{Model: "test-model", Tools: []Tool{CheckGoSyntaxTool}}

	req := c.buildRequest(messages, opts)

	// Сообщения: роль tool и поля вызовов замаплены в go-openai.
	require.Len(t, req.Messages, 3)
	assert.Equal(t, "user", req.Messages[0].Role)

	assert.Equal(t, "assistant", req.Messages[1].Role)
	require.Len(t, req.Messages[1].ToolCalls, 1)
	assert.Equal(t, "call_1", req.Messages[1].ToolCalls[0].ID)
	assert.Equal(t, "check_go_syntax", req.Messages[1].ToolCalls[0].Function.Name)
	// Аргументы — JSON-строка (wire-формат OpenAI).
	assert.Contains(t, req.Messages[1].ToolCalls[0].Function.Arguments, "package main")

	assert.Equal(t, "tool", req.Messages[2].Role)
	assert.Equal(t, "call_1", req.Messages[2].ToolCallID)
	assert.Equal(t, "Valid", req.Messages[2].Content)

	// Список инструментов в запросе.
	require.Len(t, req.Tools, 1)
	require.NotNil(t, req.Tools[0].Function)
	assert.Equal(t, "check_go_syntax", req.Tools[0].Function.Name)
	paramsJSON, err := json.Marshal(req.Tools[0].Function.Parameters)
	require.NoError(t, err)
	assert.Contains(t, string(paramsJSON), "file_content")
}

func TestBuildRequestWithoutToolsUnchanged(t *testing.T) {
	// Обратная совместимость: обычные сообщения мапятся как раньше.
	c := &LLMClient{}
	req := c.buildRequest([]Message{{Role: "user", Content: "привет"}}, ChatOptions{Model: "m"})

	require.Len(t, req.Messages, 1)
	assert.Equal(t, "user", req.Messages[0].Role)
	assert.Empty(t, req.Tools)
}
