// AGENT-UI-01: обработка команд и сообщений агента в корневом компоненте App.
// Методы вынесены из app.go, чтобы интеграция агента не раздувала основной
// файл TUI (поля agentPanel/showAgent/agentRun/agentRunner — в App).
package ui

import (
	"fmt"
	"os"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

// runAgentCommand выполняет chat-команду агента («agent <задача>», «agent
// history», «agent resume <id>»). Вызывается из Update при Enter в чате.
func (a *App) runAgentCommand(c agentCommand) tea.Cmd {
	switch c.Kind {
	case agentCmdHistory:
		a.chat.AddSystemMessage(a.agentHistoryText())
		return nil

	case agentCmdResume:
		id := strings.TrimSpace(c.SessionID)
		if id == "" {
			a.chat.AddSystemMessage("Использование: agent resume <id> (см. agent history)")
			return nil
		}
		sess, err := a.agentRunner.LoadSession(id)
		if err != nil {
			a.chat.AddSystemMessage("⚠ Агент: сессия не найдена: " + id)
			return nil
		}
		// Возобновление — повторный запуск сохранённой задачи (агент
		// стартует с чистого контекста; история доступна через agent history).
		return a.startAgent(sess.Task)

	default: // agentCmdRun
		task := strings.TrimSpace(c.Task)
		if task == "" {
			a.chat.AddSystemMessage(agentUsageHint)
			return nil
		}
		return a.startAgent(task)
	}
}

// agentUsageHint — подсказка использования команды агента.
const agentUsageHint = "Использование: agent <задача> · agent history · agent resume <id>"

// startAgent запускает агента в горутине, открывает панель и возвращает
// команду доставки первого сообщения потока. Последующие сообщения доставляет
// панель через SetPump (nextMsgCmd после каждого Update).
func (a *App) startAgent(task string) tea.Cmd {
	if a.agentPanel.Running() {
		a.chat.AddSystemMessage("⚠ Агент уже работает: " + a.agentPanel.Task())
		return nil
	}
	run, err := a.agentRunner.Start(task)
	if err != nil {
		a.chat.AddSystemMessage("⚠ Ошибка запуска агента: " + err.Error())
		return nil
	}
	a.agentRun = run
	a.showAgent = true
	a.focus = FocusChat
	a.agentPanel.SetPump(run.Pump())
	a.agentPanel.Begin(task, run.MaxIterations())
	return a.nextAgentMsg()
}

// nextAgentMsg — команда чтения первого сообщения из насоса раннера.
func (a *App) nextAgentMsg() tea.Cmd {
	run := a.agentRun
	if run == nil {
		return nil
	}
	pump := run.Pump()
	return func() tea.Msg {
		msg, ok := <-pump
		if !ok {
			// Насос закрыт без agentDoneMsg (запасной вариант).
			return agentDoneMsg{}
		}
		return msg
	}
}

// cancelAgent отменяет работающего агента через context (Ctrl+C).
func (a *App) cancelAgent() {
	if a.agentRun != nil {
		a.agentRun.Cancel()
	}
	a.notice = "агент: отмена…"
}

// respondAgentApproval передаёт решение пользователя по подтверждению
// операции и закрывает модальное окно.
func (a *App) respondAgentApproval(approved bool) {
	if a.agentRun != nil {
		a.agentRun.Respond(approved)
	}
	a.agentPanel.ResolveApproval()
	verb := "одобрено ✓"
	if !approved {
		verb = "отклонено ✗"
	}
	a.notice = "агент: операция " + verb
}

// onAgentFinished вызывается при получении agentDoneMsg: звуковой сигнал,
// уведомление в статус-баре и освобождение ссылки на запуск.
func (a *App) onAgentFinished() {
	if a.agentRunner.SoundEnabled() {
		// Звуковой сигнал терминала (BEL): работает в большинстве эмуляторов.
		_, _ = fmt.Fprint(os.Stdout, "\a")
	}
	switch err := a.agentPanel.LastError(); {
	case err == nil:
		a.notice = "✓ агент завершён"
	default:
		a.notice = truncRunes("⚠ агент: "+err.Error(), 80)
	}
	a.agentRun = nil
}

// agentHistoryText — текст списка последних сессий для чата (AGENT-UI-06).
func (a *App) agentHistoryText() string {
	sessions, err := a.agentRunner.History(10)
	if err != nil {
		return "⚠ Агент: история недоступна: " + err.Error()
	}
	if len(sessions) == 0 {
		return "История агента пуста. Запустите задачу командой «agent <задача>»."
	}
	var b strings.Builder
	b.WriteString("📚 История сессий агента (последние 10):\n")
	for _, s := range sessions {
		id := s.ID
		if len(id) > 8 {
			id = id[:8]
		}
		b.WriteString(fmt.Sprintf("  %s · %s · итераций: %d · токены: %d\n", id, s.Status, s.Iterations, s.TokensUsed))
		b.WriteString(fmt.Sprintf("     %s\n", truncRunes(s.Task, 70)))
	}
	b.WriteString("Возобновление: agent resume <id>")
	return b.String()
}
