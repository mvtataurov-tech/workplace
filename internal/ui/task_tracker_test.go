package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	workapp "github.com/mvtataurov-tech/workplace/internal/app"
	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/storage"
)

// sampleTracker: epic_001 → feature_auth (login, logout), feature_pay (checkout).
func sampleTracker(t *testing.T) *TaskTracker {
	t.Helper()
	tr := NewTaskTracker()
	require.NoError(t, tr.AddFeature("feature_auth", "epic_001"))
	require.NoError(t, tr.AddFeature("feature_pay", "epic_001"))
	require.NoError(t, tr.AddStory("story_login", "feature_auth"))
	require.NoError(t, tr.AddStory("story_logout", "feature_auth"))
	require.NoError(t, tr.AddStory("story_checkout", "feature_pay"))
	return tr
}

func TestTaskTrackerTree(t *testing.T) {
	tracker := NewTaskTracker()
	require.NoError(t, tracker.AddFeature("feature_auth", "epic_001"))
	require.NoError(t, tracker.AddStory("story_login", "feature_auth"))

	tree := tracker.GetTree()
	assert.Equal(t, 1, len(tree.Features))
	assert.Equal(t, 1, len(tree.Features[0].Stories))
}

func TestTaskTrackerAddErrors(t *testing.T) {
	tr := NewTaskTracker()
	assert.Error(t, tr.AddFeature("f", "other_epic"))
	assert.Error(t, tr.AddStory("s", "missing"))
	require.NoError(t, tr.AddFeature("f", "epic_001"))
	assert.Error(t, tr.AddFeature("f", "epic_001"))
	require.NoError(t, tr.AddStory("s", "f"))
	assert.Error(t, tr.AddStory("s", "f"))
}

func TestTaskTrackerNavigation(t *testing.T) {
	tracker := sampleTracker(t)
	// 1 эпик + 2 фичи + 3 истории.
	require.Len(t, tracker.Rows(), 6)

	tracker.MoveDown()
	assert.Equal(t, 1, tracker.SelectedIndex())

	tracker.MoveUp()
	tracker.MoveUp() // выше нуля не уходит
	assert.Equal(t, 0, tracker.SelectedIndex())

	for i := 0; i < 20; i++ {
		tracker.MoveDown()
	}
	assert.Equal(t, 5, tracker.SelectedIndex(), "ниже последней строки не уходит")
}

func TestTaskTrackerCollapseExpand(t *testing.T) {
	tr := sampleTracker(t)

	// Курсор на feature_auth → ← сворачивает, скрывая 2 истории.
	tr.MoveDown()
	row, _ := tr.Selected()
	require.Equal(t, "feature_auth", row.ID)
	tr.Collapse()
	assert.Len(t, tr.Rows(), 4)

	// → разворачивает обратно.
	tr.Expand()
	assert.Len(t, tr.Rows(), 6)

	// → на развёрнутой ветке переходит к первому ребёнку.
	tr.Expand()
	row, _ = tr.Selected()
	assert.Equal(t, "story_login", row.ID)

	// ← на листе переходит к родителю.
	tr.Collapse()
	row, _ = tr.Selected()
	assert.Equal(t, "feature_auth", row.ID)

	// Сворачивание эпика прячет всё остальное.
	tr.MoveUp()
	tr.Collapse()
	assert.Len(t, tr.Rows(), 1)
	tr.Toggle()
	assert.Len(t, tr.Rows(), 6)
}

func TestTaskTrackerSelectedSurvivesCollapse(t *testing.T) {
	tr := sampleTracker(t)
	// Выбрали историю в последней фиче, свернули эпик из дерева данных.
	for i := 0; i < 5; i++ {
		tr.MoveDown()
	}
	tr.collapsed["feature_pay"] = true
	tr.SetTree(tr.GetTree())
	row, ok := tr.Selected()
	require.True(t, ok)
	assert.LessOrEqual(t, tr.SelectedIndex(), len(tr.Rows())-1)
	assert.NotEmpty(t, row.ID)
}

func TestTaskTrackerHandleKey(t *testing.T) {
	tr := sampleTracker(t)

	handled, sel := tr.HandleKey("down")
	assert.True(t, handled)
	assert.Nil(t, sel)

	handled, sel = tr.HandleKey("enter")
	assert.True(t, handled)
	require.NotNil(t, sel)
	assert.Equal(t, "feature_auth", sel.ID)

	handled, _ = tr.HandleKey("left")
	assert.True(t, handled)
	assert.Len(t, tr.Rows(), 4)

	handled, _ = tr.HandleKey("x")
	assert.False(t, handled)
	assert.True(t, tr.Update(tea.KeyMsg{Type: tea.KeyDown}))
}

func TestTaskTrackerStatusColors(t *testing.T) {
	cases := []struct {
		status domain.TaskStatus
		icon   string
		color  string
	}{
		{domain.TaskDraft, "○", "#808080"},      // серый
		{domain.TaskInProgress, "◐", "#e0af68"}, // жёлтый
		{domain.TaskDone, "●", "#9ece6a"},       // зелёный
	}
	for _, c := range cases {
		icon, style := taskStatusIcon(c.status)
		assert.Equal(t, c.icon, icon)
		assert.Equal(t, lipgloss.Color(c.color), style.GetForeground(), string(c.status))
	}
}

func TestTaskTrackerDerivedStatuses(t *testing.T) {
	tr := sampleTracker(t)
	tree := tr.GetTree()

	// Нет работы → draft.
	assert.Equal(t, domain.TaskDraft, tree.Features[0].EffectiveStatus())

	tree.Features[0].Stories[0].Status = domain.TaskInProgress
	assert.Equal(t, domain.TaskInProgress, tree.Features[0].EffectiveStatus())
	assert.Equal(t, domain.TaskInProgress, tr.Rows()[0].Status, "эпик в работе")

	for _, s := range tree.Features[0].Stories {
		s.Status = domain.TaskDone
	}
	assert.Equal(t, domain.TaskDone, tree.Features[0].EffectiveStatus())
	assert.Equal(t, domain.TaskInProgress, tr.Rows()[0].Status)
}

func TestTaskTrackerView(t *testing.T) {
	tr := sampleTracker(t)
	tr.GetTree().Features[0].Stories[0].Title = strings.Repeat("Ж", 60)
	tr.MoveDown()

	view := tr.View(SidebarInnerWidth, true)
	lines := strings.Split(view, "\n")
	assert.Len(t, lines, 6)
	assert.Contains(t, view, "feature_auth")
	assert.Contains(t, view, "▾")
	assert.Contains(t, view, "…", "длинный заголовок усечён по рунам")

	tr.Collapse()
	assert.Contains(t, tr.View(SidebarInnerWidth, true), "▸")
}

// --- Интеграция с App ----------------------------------------------------

func newTaskApp(t *testing.T) (*App, string) {
	t.Helper()
	dir := t.TempDir()
	app := NewAppWithClient(nil)
	svc := workapp.NewTaskService(storage.NewTaskStore(filepath.Join(dir, ".workplace")), nil)
	app.SetTaskService(svc)
	return app, dir
}

func sendChat(t *testing.T, a *App, text string) {
	t.Helper()
	a.focus = FocusChat
	a.chat.input = text
	a.Update(tea.KeyMsg{Type: tea.KeyEnter})
}

func lastSystemMessage(a *App) string {
	if n := len(a.chat.messages); n > 0 {
		return a.chat.messages[n-1].Content
	}
	return ""
}

func TestAppTaskCommands(t *testing.T) {
	a, _ := newTaskApp(t)

	sendChat(t, a, "feature feature_auth Авторизация")
	assert.Contains(t, lastSystemMessage(a), "Фича feature_auth создана")

	sendChat(t, a, "story story_login feature_auth Форма входа")
	assert.Contains(t, lastSystemMessage(a), "История story_login создана")

	rows := a.tasks.Rows()
	require.Len(t, rows, 3)
	assert.Equal(t, "Форма входа", rows[2].Title)
	assert.Equal(t, "", a.chat.InputText(), "команда не остаётся в поле ввода")

	sendChat(t, a, "status story_login in_progress")
	assert.Equal(t, domain.TaskInProgress, a.tasks.Rows()[2].Status)

	sendChat(t, a, "status story_login bogus")
	assert.Contains(t, lastSystemMessage(a), "⚠")

	sendChat(t, a, "story s2 missing_feature X")
	assert.Contains(t, lastSystemMessage(a), "⚠")

	// Усечённая команда — подсказка, а не ошибка паники.
	sendChat(t, a, "story only_id")
	assert.Contains(t, lastSystemMessage(a), "Команды задач")
}

func TestAppTaskFocusAndKeys(t *testing.T) {
	a, _ := newTaskApp(t)
	require.NoError(t, a.taskService.CreateFeature(&domain.Feature{ID: "f1", Title: "Фича"}))
	require.NoError(t, a.taskService.CreateStory(&domain.Story{ID: "s1", ParentID: "f1", Title: "История"}))
	a.refreshTasks()

	a.focus = FocusSidebar
	a.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'t'}})
	require.Equal(t, FocusTasks, a.focus)

	stage := a.currentStageIndex
	a.Update(tea.KeyMsg{Type: tea.KeyDown})
	assert.Equal(t, 1, a.tasks.SelectedIndex())
	assert.Equal(t, stage, a.currentStageIndex, "стрелки в режиме задач не листают этапы")

	a.Update(tea.KeyMsg{Type: tea.KeyLeft})
	assert.Len(t, a.tasks.Rows(), 2)
	a.Update(tea.KeyMsg{Type: tea.KeyRight})
	assert.Len(t, a.tasks.Rows(), 3)

	a.Update(tea.KeyMsg{Type: tea.KeyEnter})
	assert.Contains(t, lastSystemMessage(a), "feature")

	// Видимость дерева в сайдбаре.
	assert.Contains(t, a.View(), "Задачи")

	a.Update(tea.KeyMsg{Type: tea.KeyEsc})
	assert.Equal(t, FocusSidebar, a.focus)
}

func TestAppTaskSyncMessage(t *testing.T) {
	a, _ := newTaskApp(t)
	a.Update(taskSyncMsg{changed: []string{"s1"}})
	assert.Contains(t, lastSystemMessage(a), "s1")
	a.Update(taskSyncMsg{})
	assert.Contains(t, lastSystemMessage(a), "актуальны")
}

func TestTaskFilesInWorkplaceDir(t *testing.T) {
	a, dir := newTaskApp(t)
	sendChat(t, a, "feature feature_auth Авторизация")
	sendChat(t, a, "story story_login feature_auth Вход")

	for _, p := range []string{"features/feature_auth.md", "stories/story_login.md"} {
		_, err := os.Stat(filepath.Join(dir, ".workplace", p))
		assert.NoError(t, err, p)
	}
}
