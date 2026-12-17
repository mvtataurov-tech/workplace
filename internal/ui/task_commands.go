package ui

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	workapp "github.com/mvtataurov-tech/workplace/internal/app"
	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// taskSyncMsg — результат асинхронной синхронизации статусов с Git.
type taskSyncMsg struct {
	changed []string
	err     error
}

// SetTaskService подключает сервис таск-трекера и загружает дерево.
func (a *App) SetTaskService(svc *workapp.TaskService) {
	a.taskService = svc
	if a.tasks == nil {
		a.tasks = NewTaskTracker()
	}
	a.refreshTasks()
}

// refreshTasks перечитывает дерево из хранилища.
func (a *App) refreshTasks() {
	if a.taskService == nil {
		return
	}
	tree, err := a.taskService.Tree()
	if err != nil {
		a.chat.AddSystemMessage("⚠ Ошибка чтения задач: " + err.Error())
		return
	}
	a.tasks.SetTree(tree)
}

// tasksSection — секция «Задачи» для сайдбара.
func (a *App) tasksSection() string {
	if a.tasks == nil {
		return ""
	}
	hint := "t — задачи"
	if a.focus == FocusTasks {
		hint = "↑↓←→ Enter · r · Esc"
	}
	return titleStyle.Render("Задачи") + "\n" +
		a.tasks.View(SidebarInnerWidth, a.focus == FocusTasks) + "\n" +
		focusStyle.Render(hint)
}

// handleTaskKey обрабатывает клавиши при фокусе на дереве задач.
func (a *App) handleTaskKey(key string) (bool, tea.Cmd) {
	switch key {
	case "esc", "t":
		a.focus = FocusSidebar
		return true, nil
	case "r":
		return true, a.syncTasksCmd()
	}

	handled, selected := a.tasks.HandleKey(key)
	if selected != nil {
		a.chat.AddSystemMessage(describeTask(*selected))
	}
	return handled, nil
}

// describeTask — текст для чата при выборе задачи (Enter).
func describeTask(r TaskRow) string {
	icon, _ := taskStatusIcon(r.Status)
	text := fmt.Sprintf("%s %s «%s» — %s", icon, r.Kind, r.Title, r.Status)
	if r.Kind != TaskKindEpic {
		text += fmt.Sprintf(" (id: %s, родитель: %s)", r.ID, r.ParentID)
	}
	if r.Branch != "" {
		text += ", ветка " + r.Branch
	}
	return text
}

// syncTasksCmd запускает синхронизацию статусов с PR в фоне
// (gh может отвечать долго — интерфейс не блокируем).
func (a *App) syncTasksCmd() tea.Cmd {
	if a.taskService == nil {
		return nil
	}
	svc := a.taskService
	a.chat.AddSystemMessage("Синхронизация статусов с Git…")
	return func() tea.Msg {
		changed, err := svc.SyncStatuses()
		return taskSyncMsg{changed: changed, err: err}
	}
}

// handleTaskSync показывает итог синхронизации и обновляет дерево.
func (a *App) handleTaskSync(msg taskSyncMsg) {
	a.refreshTasks()
	if len(msg.changed) > 0 {
		a.chat.AddSystemMessage("✓ Статусы обновлены: " + strings.Join(msg.changed, ", "))
	} else if msg.err == nil {
		a.chat.AddSystemMessage("✓ Статусы актуальны")
	}
	if msg.err != nil {
		a.chat.AddSystemMessage("⚠ Ошибка синхронизации: " + msg.err.Error())
	}
}

// taskUsage — подсказки по командам таск-трекера.
const taskUsage = "Команды задач:\n" +
	"feature <id> <название> — новая фича под текущим эпиком\n" +
	"story <id> <feature_id> <название> — новая история + git-ветка feature/<id>\n" +
	"status <story_id> <draft|in_progress|done> — статус истории\n" +
	"sync — статусы историй по pull request'ам"

// runTaskCommand разбирает chat-команды таск-трекера. Возвращает
// handled=true, если ввод — команда трекера (успешная или с ошибкой).
func (a *App) runTaskCommand(input string) (bool, tea.Cmd) {
	fields := strings.Fields(strings.TrimPrefix(strings.TrimSpace(input), ":"))
	if len(fields) == 0 {
		return false, nil
	}
	name := strings.ToLower(fields[0])
	args := fields[1:]

	switch name {
	case "feature", "story", "status", "sync":
	default:
		return false, nil
	}
	if a.taskService == nil {
		a.chat.AddSystemMessage("⚠ Таск-трекер не настроен")
		return true, nil
	}

	fail := func(err error) (bool, tea.Cmd) {
		a.chat.AddSystemMessage("⚠ " + err.Error())
		return true, nil
	}

	switch name {
	case "sync":
		return true, a.syncTasksCmd()

	case "feature":
		if len(args) < 2 {
			a.chat.AddSystemMessage(taskUsage)
			return true, nil
		}
		f := &domain.Feature{ID: args[0], Title: strings.Join(args[1:], " ")}
		if err := a.taskService.CreateFeature(f); err != nil {
			return fail(err)
		}
		a.refreshTasks()
		a.chat.AddSystemMessage(fmt.Sprintf("✓ Фича %s создана", f.ID))

	case "story":
		if len(args) < 3 {
			a.chat.AddSystemMessage(taskUsage)
			return true, nil
		}
		st := &domain.Story{ID: args[0], ParentID: args[1], Title: strings.Join(args[2:], " ")}
		if err := a.taskService.CreateStory(st); err != nil {
			return fail(err)
		}
		a.refreshTasks()
		msg := fmt.Sprintf("✓ История %s создана", st.ID)
		if st.Branch != "" {
			msg += ", ветка " + st.Branch
		}
		a.chat.AddSystemMessage(msg)

	case "status":
		if len(args) != 2 {
			a.chat.AddSystemMessage(taskUsage)
			return true, nil
		}
		status, err := domain.ParseTaskStatus(args[1])
		if err != nil {
			return fail(err)
		}
		if err := a.taskService.SetStoryStatus(args[0], status); err != nil {
			return fail(err)
		}
		a.refreshTasks()
		a.chat.AddSystemMessage(fmt.Sprintf("✓ Статус %s: %s", args[0], status))
	}
	return true, nil
}
