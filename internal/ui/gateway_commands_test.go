package ui

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/mcp"
)

type fakeGateway struct {
	tools   []mcp.GatewayTool
	res     *mcp.GatewayResult
	err     error
	gotName string
	gotArgs map[string]any
}

func (f *fakeGateway) ListTools(context.Context) ([]mcp.GatewayTool, error) { return f.tools, f.err }
func (f *fakeGateway) CallTool(_ context.Context, n string, a map[string]any) (*mcp.GatewayResult, error) {
	f.gotName, f.gotArgs = n, a
	return f.res, f.err
}

func lastChat(a *App) string { return a.chat.messages[len(a.chat.messages)-1].Content }

func TestGatewayCommandNotConfigured(t *testing.T) {
	a := NewApp()
	a.SetGateway(nil)
	handled, cmd := a.runGatewayCommand("mcp tools")
	assert.True(t, handled)
	assert.Nil(t, cmd)
	assert.Contains(t, lastChat(a), "не настроен")

	handled, _ = a.runGatewayCommand("привет")
	assert.False(t, handled)
}

func TestGatewayCommandTools(t *testing.T) {
	a := NewApp()
	a.SetGateway(&fakeGateway{tools: []mcp.GatewayTool{{Name: "whoami", Description: "кто  я"}, {Name: "billing_list"}}})
	handled, cmd := a.runGatewayCommand("mcp tools")
	require.True(t, handled)
	msg := cmd().(gatewayMsg)
	a.handleGateway(msg)
	out := lastChat(a)
	assert.Contains(t, out, "Инструменты шлюза (2)")
	assert.Contains(t, out, "- whoami: кто я")
	assert.Less(t, indexOf(out, "billing_list"), indexOf(out, "whoami"), "по алфавиту")
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func TestGatewayCommandCall(t *testing.T) {
	a := NewApp()
	fg := &fakeGateway{res: &mcp.GatewayResult{Text: "ok"}}
	a.SetGateway(fg)

	_, cmd := a.runGatewayCommand(`mcp call listUsers {"limit": 5, "q": "a b"}`)
	a.handleGateway(cmd().(gatewayMsg))
	assert.Equal(t, "listUsers", fg.gotName)
	assert.EqualValues(t, 5, fg.gotArgs["limit"])
	assert.Equal(t, "a b", fg.gotArgs["q"])
	assert.Equal(t, "ok", lastChat(a))

	_, cmd = a.runGatewayCommand("mcp call whoami")
	_ = cmd()
	assert.Empty(t, fg.gotArgs)

	// ошибка инструмента и ошибка транспорта
	fg.res = &mcp.GatewayResult{Text: "плохо", IsError: true}
	_, cmd = a.runGatewayCommand("mcp call x")
	a.handleGateway(cmd().(gatewayMsg))
	assert.Contains(t, lastChat(a), "инструмент вернул ошибку: плохо")
	fg.err = errors.New("нет сети")
	_, cmd = a.runGatewayCommand("mcp call x")
	a.handleGateway(cmd().(gatewayMsg))
	assert.Contains(t, lastChat(a), "нет сети")

	// некорректный JSON и подсказки
	handled, cmd := a.runGatewayCommand("mcp call x {oops")
	assert.True(t, handled)
	assert.Nil(t, cmd)
	assert.Contains(t, lastChat(a), "JSON-объектом")
	for _, in := range []string{"mcp", "mcp call", "mcp zzz"} {
		_, cmd = a.runGatewayCommand(in)
		assert.Nil(t, cmd)
		assert.Contains(t, lastChat(a), "Команды MCP-шлюза")
	}
	a.handleGateway(gatewayMsg{})
	assert.Equal(t, "(пустой ответ)", lastChat(a))
	assert.Equal(t, "Шлюз не публикует инструментов", formatGatewayTools(nil))
}
