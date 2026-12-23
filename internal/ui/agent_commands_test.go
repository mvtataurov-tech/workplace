package ui

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAgentCommand_Parse — AGENT-UI-08: парсинг «agent <задача>».
func TestAgentCommand_Parse(t *testing.T) {
	tests := []struct {
		name  string
		input string
		ok    bool
		want  agentCommand
	}{
		{
			name: "agent с задачей", input: "agent исправь баг в парсере",
			ok: true, want: agentCommand{Kind: agentCmdRun, Task: "исправь баг в парсере"},
		},
		{
			name: "/agent со слэшем", input: "/agent добавь тесты",
			ok: true, want: agentCommand{Kind: agentCmdRun, Task: "добавь тесты"},
		},
		{
			name: "регистр не важен", input: "AGENT Refactor pkg/ui",
			ok: true, want: agentCommand{Kind: agentCmdRun, Task: "Refactor pkg/ui"},
		},
		{
			name: "голый agent — подсказка", input: "agent",
			ok: true, want: agentCommand{Kind: agentCmdRun},
		},
		{
			name: "голый /agent", input: "/agent",
			ok: true, want: agentCommand{Kind: agentCmdRun},
		},
		{
			name: "history", input: "agent history",
			ok:   true, want: agentCommand{Kind: agentCmdHistory},
		},
		{
			name: "история по-русски", input: "/agent история",
			ok:   true, want: agentCommand{Kind: agentCmdHistory},
		},
		{
			name: "resume с ID", input: "agent resume abc123def456",
			ok:   true, want: agentCommand{Kind: agentCmdResume, SessionID: "abc123def456"},
		},
		{
			name: "продолжить по-русски", input: "agent продолжить abc123",
			ok:   true, want: agentCommand{Kind: agentCmdResume, SessionID: "abc123"},
		},
		{
			name: "resume без ID", input: "agent resume",
			ok:   true, want: agentCommand{Kind: agentCmdResume},
		},
		// Не команды агента.
		{name: "build", input: "build go test ./...", ok: false},
		{name: "утверждаю", input: "утверждаю", ok: false},
		{name: "обычный текст", input: "агент бы починил", ok: false},
		{name: "префикс agentboard", input: "agentboard refresh", ok: false},
		{name: "пусто", input: "  ", ok: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := parseAgentCommand(tt.input)
			require.Equal(t, tt.ok, ok)
			if ok {
				assert.Equal(t, tt.want, got)
			}
		})
	}
}
