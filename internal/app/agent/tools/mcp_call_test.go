package tools

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/mcp"
)

// fakeMCPCaller — заглушка MCP-клиента (CallTool).
type fakeMCPCaller struct {
	res        *mcp.GatewayResult
	err        error
	lastServer string // имя инструмента, с которым вызван CallTool
	lastArgs   map[string]any
}

func (f *fakeMCPCaller) CallTool(ctx context.Context, name string, args map[string]any) (*mcp.GatewayResult, error) {
	f.lastServer = name
	f.lastArgs = args
	return f.res, f.err
}

// --- TestMcpCall (AGENT-MCP-01) -------------------------------------------------------------------

func TestMcpCall_Success(t *testing.T) {
	caller := &fakeMCPCaller{res: &mcp.GatewayResult{Text: `{"status":"ok"}`}}
	tool := NewMCPCallTool(caller, []string{"gateway"})

	res, err := tool.Execute(context.Background(), map[string]any{
		"server": "gateway",
		"tool":   "jira_search",
		"args":   map[string]any{"query": "WP-42"},
	})
	require.NoError(t, err)
	require.False(t, res.IsError)
	require.Equal(t, `{"status":"ok"}`, res.Output)
	require.Equal(t, "jira_search", caller.lastServer)
	require.Equal(t, map[string]any{"query": "WP-42"}, caller.lastArgs)

	// Инструмент с ошибкой (isError) — негативный observation.
	caller.res = &mcp.GatewayResult{Text: "boom", IsError: true}
	res, err = tool.Execute(context.Background(), map[string]any{
		"server": "gateway", "tool": "jira_search",
	})
	require.NoError(t, err)
	require.True(t, res.IsError)

	// Отсутствует server — Go-ошибка.
	_, err = tool.Execute(context.Background(), map[string]any{"tool": "x"})
	require.Error(t, err)
}

func TestMcpCall_ServerNotAllowed(t *testing.T) {
	caller := &fakeMCPCaller{res: &mcp.GatewayResult{Text: "secret"}}
	tool := NewMCPCallTool(caller, []string{"gateway", "jira"})

	res, err := tool.Execute(context.Background(), map[string]any{
		"server": "evil-server",
		"tool":   "run_shell",
	})
	require.NoError(t, err)
	require.True(t, res.IsError)
	require.Contains(t, res.Output, "не разрешён")
	require.Contains(t, res.Output, "gateway")
	// До сервера дело не дошло.
	require.Equal(t, "", caller.lastServer)

	// Разрешённый сервер проходит (регистронезависимо).
	res, err = tool.Execute(context.Background(), map[string]any{
		"server": "Gateway",
		"tool":   "ping",
	})
	require.NoError(t, err)
	require.False(t, res.IsError)
}

func TestMcpCall_ServerUnavailable(t *testing.T) {
	caller := &fakeMCPCaller{err: context.DeadlineExceeded}
	tool := NewMCPCallTool(caller, nil) // пустой whitelist — все серверы

	res, err := tool.Execute(context.Background(), map[string]any{
		"server": "gateway",
		"tool":   "ping",
	})
	require.NoError(t, err)
	require.True(t, res.IsError)
	// Понятное сообщение для LLM.
	require.Contains(t, res.Output, "недоступен")
}
