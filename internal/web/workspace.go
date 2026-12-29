// Методы веб-слоя для интеграции с менеджером воркспейсов
// (app.WorkspaceManager): контекст сессий агента производный от поколения
// фоновых задач, перепривязка корня проекта и файловых инструментов при
// переключении, отмена всех выполняющихся сессий.
package web

import (
	"context"

	"github.com/mvtataurov-tech/workplace/internal/app"
	"github.com/mvtataurov-tech/workplace/internal/app/agent"
	"github.com/mvtataurov-tech/workplace/internal/app/agent/tools"
)

// SetWorkspace включает управление воркспейсом: контекты сессий агента
// производятся от поколения фоновых задач менеджера (переключение проекта
// отменяет активные сессии с context canceled), а каждая сессия регистрируется
// через Track, чтобы SwitchWorkspace дожил её до завершения (до 5 секунд).
func (s *AgentService) SetWorkspace(w *app.WorkspaceManager) { s.workspace = w }

// RegisterFileTool регистрирует файловый инструмент агента для перепривязки
// корня проекта при переключении воркспейса (RebindDir). Вызывается из
// assembly при сборке набора инструментов.
func (s *AgentService) RegisterFileTool(t tools.RootSetter) {
	if t == nil {
		return
	}
	s.fileTools = append(s.fileTools, t)
}

// RebindDir переключает сервис на новый корень проекта: рабочая директория
// и корни всех зарегистрированных файловых инструментов. Вызывается слушателем
// OnSwitch после успешного SwitchWorkspace.
func (s *AgentService) RebindDir(dir string) {
	s.workDir = dir
	for _, t := range s.fileTools {
		t.SetRootDir(dir)
	}
}

// CancelAllRunning отменяет все выполняющиеся сессии агента и возвращает
// их число. При переключении воркспейса сессии уже отменены сменой поколения
// контекста; метод — явная гарантия (и подстраховка для сессий, стартовавших
// между отменой и перепривязкой). Завершение каждой сессии отслеживается
// менеджером через Track.
func (s *AgentService) CancelAllRunning() int {
	s.mu.Lock()
	var cancels []context.CancelFunc
	for _, sess := range s.sessions {
		sess.mu.Lock()
		if sess.status == agent.SessionStatusRunning && sess.cancel != nil {
			cancels = append(cancels, sess.cancel)
		}
		sess.mu.Unlock()
	}
	s.mu.Unlock()

	for _, cancel := range cancels {
		cancel()
	}
	return len(cancels)
}
