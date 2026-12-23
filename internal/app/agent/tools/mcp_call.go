package tools

import (
	"context"
	"fmt"
	"strings"

	"github.com/mvtataurov-tech/workplace/internal/app/agent"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/mcp"
)

// MCPCaller — узкий интерфейс вызова инструмента MCP-сервера.
// Удовлетворяется *mcp.Gateway (CallTool).
type MCPCaller interface {
	CallTool(ctx context.Context, name string, args map[string]any) (*mcp.GatewayResult, error)
}

var _ MCPCaller = (*mcp.Gateway)(nil)

// MCPCallTool — вызов инструмента MCP-сервера (AGENT-MCP-01).
// Сервер обязан входить в whitelist разрешённых (из config.yaml,
// agent.allowed_mcp_servers); пустой whitelist — все настроенные серверы.
type MCPCallTool struct {
	Caller          MCPCaller
	AllowedServers  []string // whitelist серверов; пусто — разрешены все
}

// NewMCPCallTool создаёт инструмент mcp_call.
func NewMCPCallTool(caller MCPCaller, allowedServers []string) *MCPCallTool {
	return &MCPCallTool{Caller: caller, AllowedServers: allowedServers}
}

// Name — имя инструмента.
func (t *MCPCallTool) Name() string { return "mcp_call" }

// Description — описание для LLM.
func (t *MCPCallTool) Description() string {
	return "Вызывает инструмент внешнего MCP-сервера. Параметры: server — имя сервера " +
		"(например, gateway); tool — имя инструмента сервера; args — объект аргументов (JSON)."
}

// Parameters — JSON Schema аргументов.
func (t *MCPCallTool) Parameters() agent.Schema {
	return agent.Schema{
		Type: "object",
		Properties: map[string]*agent.Property{
			"server": {Type: "string", Description: "Имя MCP-сервера (например, gateway)"},
			"tool":   {Type: "string", Description: "Имя инструмента сервера"},
			"args":   {Type: "object", Description: "Аргументы инструмента (JSON-объект, необязательно)"},
		},
		Required: []string{"server", "tool"},
	}
}

// serverAllowed проверяет сервер по whitelist.
func (t *MCPCallTool) serverAllowed(server string) bool {
	if len(t.AllowedServers) == 0 {
		return true
	}
	for _, s := range t.AllowedServers {
		if strings.EqualFold(strings.TrimSpace(s), server) {
			return true
		}
	}
	return false
}

// Execute вызывает инструмент MCP-сервера.
func (t *MCPCallTool) Execute(ctx context.Context, args map[string]any) (*agent.ToolResult, error) {
	server, err := argString(args, "server")
	if err != nil {
		return nil, err
	}
	toolName, err := argString(args, "tool")
	if err != nil {
		return nil, err
	}
	if t.Caller == nil {
		return nil, fmt.Errorf("tools: mcp_call: MCPCaller не задан")
	}

	// Whitelist серверов (AGENT-SEC-01): вызываемый сервер обязан быть разрешён.
	if !t.serverAllowed(server) {
		return &agent.ToolResult{
			Output: fmt.Sprintf("mcp_call: сервер %q не разрешён — доступны только: %s",
				server, strings.Join(t.AllowedServers, ", ")),
			IsError: true,
		}, nil
	}

	// Аргументы инструмента — необязательный JSON-объект.
	toolArgs := map[string]any{}
	if v, ok := args["args"].(map[string]any); ok {
		toolArgs = v
	}

	res, err := t.Caller.CallTool(ctx, toolName, toolArgs)
	if err != nil {
		// Сервер недоступен / транспортная ошибка — понятное сообщение для LLM.
		return &agent.ToolResult{
			Output: fmt.Sprintf("mcp_call: MCP-сервер %q недоступен или вернул ошибку транспорта: %v", server, err),
			IsError: true,
		}, nil
	}

	output := strings.TrimSpace(res.Text)
	if output == "" {
		output = "(пустой результат)"
	}
	return &agent.ToolResult{
		Output:   output,
		IsError:  res.IsError,
		Metadata: map[string]any{"server": server, "tool": toolName},
	}, nil
}
