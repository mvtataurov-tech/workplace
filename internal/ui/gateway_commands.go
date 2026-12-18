package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/mcp"
)

// gatewayClient — то, что нужно командам от клиента MCP-шлюза.
type gatewayClient interface {
	ListTools(ctx context.Context) ([]mcp.GatewayTool, error)
	CallTool(ctx context.Context, name string, args map[string]any) (*mcp.GatewayResult, error)
}

// gatewayMsg — результат асинхронной команды шлюза: готовый текст.
type gatewayMsg struct {
	text string
	err  error
}

// gatewayTimeout ограничивает одну команду (шлюз ходит в сервисы).
const gatewayTimeout = 45 * time.Second

// maxGatewayOutput — предел текста ответа в чате.
const maxGatewayOutput = 4000

const gatewayUsage = "Команды MCP-шлюза:\n" +
	"mcp tools — список инструментов\n" +
	"mcp call <инструмент> [JSON-аргументы] — вызвать инструмент"

// SetGateway подключает клиента MCP-шлюза (nil — команды недоступны).
func (a *App) SetGateway(g gatewayClient) { a.gateway = g }

// runGatewayCommand разбирает «mcp tools» и «mcp call …».
func (a *App) runGatewayCommand(input string) (bool, tea.Cmd) {
	in := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(input), ":"))
	fields := strings.Fields(in)
	if len(fields) == 0 || !strings.EqualFold(fields[0], "mcp") {
		return false, nil
	}
	if a.gateway == nil {
		a.chat.AddSystemMessage("⚠ MCP-шлюз не настроен (секция mcp.gateway в .workplace/config.yaml)")
		return true, nil
	}
	gw := a.gateway
	if len(fields) < 2 {
		a.chat.AddSystemMessage(gatewayUsage)
		return true, nil
	}
	switch strings.ToLower(fields[1]) {
	case "tools":
		a.chat.AddSystemMessage("Запрашиваю инструменты шлюза…")
		return true, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), gatewayTimeout)
			defer cancel()
			tools, err := gw.ListTools(ctx)
			if err != nil {
				return gatewayMsg{err: err}
			}
			return gatewayMsg{text: formatGatewayTools(tools)}
		}
	case "call":
		if len(fields) < 3 {
			a.chat.AddSystemMessage(gatewayUsage)
			return true, nil
		}
		name := fields[2]
		args := map[string]any{}
		// Аргументы — всё после имени инструмента, как есть (JSON может
		// содержать пробелы).
		if i := strings.Index(in, name); i >= 0 {
			if rest := strings.TrimSpace(in[i+len(name):]); rest != "" {
				if err := json.Unmarshal([]byte(rest), &args); err != nil {
					a.chat.AddSystemMessage("⚠ Аргументы должны быть JSON-объектом: " + err.Error())
					return true, nil
				}
			}
		}
		a.chat.AddSystemMessage("Вызываю " + name + "…")
		return true, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), gatewayTimeout)
			defer cancel()
			res, err := gw.CallTool(ctx, name, args)
			if err != nil {
				return gatewayMsg{err: err}
			}
			text := truncateRunes(res.Text, maxGatewayOutput)
			if res.IsError {
				return gatewayMsg{err: fmt.Errorf("инструмент вернул ошибку: %s", text)}
			}
			return gatewayMsg{text: text}
		}
	}
	a.chat.AddSystemMessage(gatewayUsage)
	return true, nil
}

// handleGateway показывает результат команды шлюза.
func (a *App) handleGateway(msg gatewayMsg) {
	if msg.err != nil {
		a.chat.AddSystemMessage("⚠ MCP-шлюз: " + msg.err.Error())
		return
	}
	if strings.TrimSpace(msg.text) == "" {
		msg.text = "(пустой ответ)"
	}
	a.chat.AddSystemMessage(msg.text)
}

func formatGatewayTools(tools []mcp.GatewayTool) string {
	if len(tools) == 0 {
		return "Шлюз не публикует инструментов"
	}
	sort.Slice(tools, func(i, j int) bool { return tools[i].Name < tools[j].Name })
	var b strings.Builder
	fmt.Fprintf(&b, "Инструменты шлюза (%d):", len(tools))
	for _, t := range tools {
		desc := strings.Join(strings.Fields(t.Description), " ")
		fmt.Fprintf(&b, "\n- %s", t.Name)
		if desc != "" {
			b.WriteString(": " + truncateRunes(desc, 100))
		}
	}
	return b.String()
}
