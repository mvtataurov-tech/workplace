// AGENT-UI-01: парсинг chat-команд агента — аналогично «утверждаю», «build» и «ci».
//
//	agent <задача>       — запустить агента с задачей;
//	/agent <задача>      — то же со слэшем;
//	agent history        — история последних 10 сессий;
//	agent resume <id>    — возобновление (повторный запуск задачи) сессии.
package ui

import "strings"

// agentCommandKind — вид команды агента.
type agentCommandKind int

const (
	// agentCmdRun — «agent <задача>»: запустить агента.
	agentCmdRun agentCommandKind = iota
	// agentCmdHistory — «agent history»: список сессий.
	agentCmdHistory
	// agentCmdResume — «agent resume <id>»: возобновить сессию.
	agentCmdResume
)

// agentCommand — разобранная команда агента.
type agentCommand struct {
	Kind      agentCommandKind
	Task      string // задача для agentCmdRun / agentCmdResume
	SessionID string // ID сессии для agentCmdResume
}

// parseAgentCommand разбирает ввод чата как команду агента. Регистронезависимо,
// допускаются префиксы «agent» и «/agent». Пустой аргумент после команды —
// agentCmdRun с пустой задачей (App показывает подсказку использования).
func parseAgentCommand(input string) (agentCommand, bool) {
	s := strings.TrimSpace(input)
	lower := strings.ToLower(s)

	var rest string
	matched := false
	for _, prefix := range []string{"agent ", "/agent "} {
		if strings.HasPrefix(lower, prefix) {
			rest = strings.TrimSpace(s[len(prefix):])
			matched = true
			break
		}
	}
	if !matched {
		switch lower {
		case "agent", "/agent":
			return agentCommand{Kind: agentCmdRun}, true
		default:
			return agentCommand{}, false
		}
	}

	restLower := strings.ToLower(rest)
	switch {
	case rest == "":
		// «agent» без аргументов — подсказка использования.
		return agentCommand{Kind: agentCmdRun}, true

	case restLower == "history" || restLower == "история":
		return agentCommand{Kind: agentCmdHistory}, true

	case restLower == "resume" || restLower == "продолжить":
		// Без ID — App покажет подсказку «agent resume <id>».
		return agentCommand{Kind: agentCmdResume}, true

	case strings.HasPrefix(restLower, "resume "):
		id := strings.TrimSpace(rest[len("resume "):])
		if id == "" {
			return agentCommand{Kind: agentCmdResume}, true
		}
		return agentCommand{Kind: agentCmdResume, SessionID: id}, true

	case strings.HasPrefix(restLower, "продолжить "):
		id := strings.TrimSpace(rest[len("продолжить "):])
		if id == "" {
			return agentCommand{Kind: agentCmdResume}, true
		}
		return agentCommand{Kind: agentCmdResume, SessionID: id}, true

	default:
		return agentCommand{Kind: agentCmdRun, Task: rest}, true
	}
}
