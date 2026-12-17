package ui

import (
	"fmt"
	"strings"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// TaskKind — вид узла дерева задач.
type TaskKind int

const (
	TaskKindEpic TaskKind = iota
	TaskKindFeature
	TaskKindStory
)

// String — человекочитаемое название вида узла.
func (k TaskKind) String() string {
	switch k {
	case TaskKindEpic:
		return "epic"
	case TaskKindFeature:
		return "feature"
	}
	return "story"
}

// Цвета статусов: draft — серый, in_progress — жёлтый, done — зелёный.
var (
	taskDraftStyle      = lipgloss.NewStyle().Foreground(lipgloss.Color("#808080"))
	taskInProgressStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("#e0af68"))
	taskDoneStyle       = lipgloss.NewStyle().Foreground(lipgloss.Color("#9ece6a"))
)

// taskStatusIcon возвращает иконку и стиль статуса задачи.
func taskStatusIcon(status domain.TaskStatus) (string, lipgloss.Style) {
	switch status {
	case domain.TaskDone:
		return "●", taskDoneStyle
	case domain.TaskInProgress:
		return "◐", taskInProgressStyle
	}
	return "○", taskDraftStyle
}

// TaskRow — видимая строка дерева (после учёта свёрнутых веток).
type TaskRow struct {
	ID         string
	ParentID   string
	Title      string
	Kind       TaskKind
	Status     domain.TaskStatus
	Depth      int  // 0 — эпик, 1 — фича, 2 — история
	Expandable bool // есть дочерние узлы
	Expanded   bool // ветка развёрнута
	Branch     string
	Priority   domain.Priority
}

// TaskTracker — сворачиваемое дерево Epic → Feature → Story с курсором.
// Не знает о хранилище: данные приходят через SetTree (или AddFeature /
// AddStory для сборки дерева вручную).
type TaskTracker struct {
	tree      *domain.TaskTree
	collapsed map[string]bool // ID свёрнутых узлов
	cursor    int             // индекс в Rows()
}

// NewTaskTracker создаёт пустой трекер с корневым эпиком по умолчанию.
func NewTaskTracker() *TaskTracker {
	return &TaskTracker{
		tree:      &domain.TaskTree{EpicID: "epic_001", EpicTitle: "Epic"},
		collapsed: make(map[string]bool),
	}
}

// SetTree заменяет дерево, сохраняя свёрнутость и выбранный узел
// (по ID; если узел исчез — курсор остаётся в допустимых пределах).
func (t *TaskTracker) SetTree(tree *domain.TaskTree) {
	if tree == nil {
		tree = &domain.TaskTree{EpicID: "epic_001", EpicTitle: "Epic"}
	}
	selected, hadSelected := t.Selected()
	t.tree = tree
	if hadSelected {
		for i, r := range t.Rows() {
			if r.ID == selected.ID {
				t.cursor = i
				break
			}
		}
	}
	t.clamp()
}

// GetTree возвращает текущее дерево.
func (t *TaskTracker) GetTree() *domain.TaskTree { return t.tree }

// AddFeature добавляет фичу под эпик parentID (заголовок = ID).
func (t *TaskTracker) AddFeature(id, parentID string) error {
	if id == "" {
		return fmt.Errorf("task tracker: пустой ID фичи")
	}
	if parentID != t.tree.EpicID {
		return fmt.Errorf("task tracker: неизвестный эпик %q", parentID)
	}
	if t.findFeature(id) != nil {
		return fmt.Errorf("task tracker: фича %q уже есть", id)
	}
	t.tree.Features = append(t.tree.Features, &domain.FeatureNode{
		Feature: domain.Feature{ID: id, ParentID: parentID, Title: id, Status: domain.TaskDraft},
	})
	return nil
}

// AddStory добавляет историю под фичу parentID (заголовок = ID).
func (t *TaskTracker) AddStory(id, parentID string) error {
	if id == "" {
		return fmt.Errorf("task tracker: пустой ID истории")
	}
	f := t.findFeature(parentID)
	if f == nil {
		return fmt.Errorf("task tracker: неизвестная фича %q", parentID)
	}
	for _, n := range t.tree.Features {
		for _, s := range n.Stories {
			if s.ID == id {
				return fmt.Errorf("task tracker: история %q уже есть", id)
			}
		}
	}
	f.Stories = append(f.Stories, &domain.Story{
		ID: id, ParentID: parentID, Title: id, Status: domain.TaskDraft,
	})
	return nil
}

func (t *TaskTracker) findFeature(id string) *domain.FeatureNode {
	for _, n := range t.tree.Features {
		if n.ID == id {
			return n
		}
	}
	return nil
}

// Rows возвращает видимые строки дерева в порядке отображения.
func (t *TaskTracker) Rows() []TaskRow {
	epicStatus := domain.TaskDraft
	rows := []TaskRow{{
		ID: t.tree.EpicID, Title: t.epicTitle(), Kind: TaskKindEpic, Depth: 0,
		Expandable: len(t.tree.Features) > 0, Expanded: !t.collapsed[t.tree.EpicID],
	}}

	// Статус эпика выводится из фич (все done → done; есть работа → in_progress).
	done, active := 0, 0
	for _, f := range t.tree.Features {
		switch f.EffectiveStatus() {
		case domain.TaskDone:
			done++
		case domain.TaskInProgress:
			active++
		}
	}
	switch {
	case len(t.tree.Features) > 0 && done == len(t.tree.Features):
		epicStatus = domain.TaskDone
	case done+active > 0:
		epicStatus = domain.TaskInProgress
	}
	rows[0].Status = epicStatus

	if t.collapsed[t.tree.EpicID] {
		return rows
	}
	for _, f := range t.tree.Features {
		rows = append(rows, TaskRow{
			ID: f.ID, ParentID: f.ParentID, Title: f.Title, Kind: TaskKindFeature,
			Status: f.EffectiveStatus(), Depth: 1, Priority: f.Priority,
			Expandable: len(f.Stories) > 0, Expanded: !t.collapsed[f.ID],
		})
		if t.collapsed[f.ID] {
			continue
		}
		for _, s := range f.Stories {
			rows = append(rows, TaskRow{
				ID: s.ID, ParentID: s.ParentID, Title: s.Title, Kind: TaskKindStory,
				Status: s.Status, Depth: 2, Branch: s.Branch, Priority: s.Priority,
			})
		}
	}
	return rows
}

func (t *TaskTracker) epicTitle() string {
	if t.tree.EpicTitle != "" {
		return t.tree.EpicTitle
	}
	return t.tree.EpicID
}

// SelectedIndex возвращает индекс выбранной строки.
func (t *TaskTracker) SelectedIndex() int { return t.cursor }

// Selected возвращает выбранную строку.
func (t *TaskTracker) Selected() (TaskRow, bool) {
	rows := t.Rows()
	if t.cursor < 0 || t.cursor >= len(rows) {
		return TaskRow{}, false
	}
	return rows[t.cursor], true
}

// MoveUp / MoveDown перемещают курсор в пределах видимых строк.
func (t *TaskTracker) MoveUp() {
	if t.cursor > 0 {
		t.cursor--
	}
}

func (t *TaskTracker) MoveDown() {
	if t.cursor < len(t.Rows())-1 {
		t.cursor++
	}
}

// Collapse (←): сворачивает развёрнутую ветку; на листе или уже
// свёрнутой ветке — переходит к родителю.
func (t *TaskTracker) Collapse() {
	row, ok := t.Selected()
	if !ok {
		return
	}
	if row.Expandable && row.Expanded {
		t.collapsed[row.ID] = true
		return
	}
	if row.Depth == 0 {
		return
	}
	for i, r := range t.Rows() {
		if r.ID == row.ParentID {
			t.cursor = i
			return
		}
	}
}

// Expand (→): разворачивает свёрнутую ветку; на развёрнутой — переходит
// к первому дочернему узлу.
func (t *TaskTracker) Expand() {
	row, ok := t.Selected()
	if !ok || !row.Expandable {
		return
	}
	if !row.Expanded {
		delete(t.collapsed, row.ID)
		return
	}
	t.MoveDown()
}

// Toggle переключает свёрнутость выбранной ветки.
func (t *TaskTracker) Toggle() {
	row, ok := t.Selected()
	if !ok || !row.Expandable {
		return
	}
	if row.Expanded {
		t.collapsed[row.ID] = true
	} else {
		delete(t.collapsed, row.ID)
	}
}

// Select (Enter) возвращает выбранную задачу.
func (t *TaskTracker) Select() (TaskRow, bool) { return t.Selected() }

func (t *TaskTracker) clamp() {
	if n := len(t.Rows()); t.cursor >= n {
		t.cursor = n - 1
	}
	if t.cursor < 0 {
		t.cursor = 0
	}
}

// HandleKey обрабатывает навигационную клавишу. Возвращает true, если
// клавиша обработана деревом; enter возвращает выбранную строку.
func (t *TaskTracker) HandleKey(key string) (handled bool, selected *TaskRow) {
	switch key {
	case "up", "k":
		t.MoveUp()
	case "down", "j":
		t.MoveDown()
	case "left":
		t.Collapse()
	case "right":
		t.Expand()
	case " ":
		t.Toggle()
	case "enter":
		if row, ok := t.Select(); ok {
			return true, &row
		}
	default:
		return false, nil
	}
	return true, nil
}

// Update — обёртка над HandleKey для tea.KeyMsg.
func (t *TaskTracker) Update(msg tea.Msg) bool {
	if km, ok := msg.(tea.KeyMsg); ok {
		handled, _ := t.HandleKey(km.String())
		return handled
	}
	return false
}

// View отрисовывает дерево шириной width символов. Курсор показывается
// только при focused.
func (t *TaskTracker) View(width int, focused bool) string {
	var b strings.Builder
	for i, r := range t.Rows() {
		marker := "  "
		if r.Expandable {
			marker = "▸ "
			if r.Expanded {
				marker = "▾ "
			}
		}
		icon, iconStyle := taskStatusIcon(r.Status)
		indent := strings.Repeat("  ", r.Depth)

		// Ширина под заголовок: общая − отступ − маркер − иконка и пробел.
		room := width - utf8.RuneCountInString(indent) - 2 - 2 - 1
		title := truncateRunes(r.Title, room)

		cursor := " "
		style := itemStyle
		if focused && i == t.cursor {
			cursor = "›"
			style = selectedStyle
		}
		b.WriteString(style.Render(cursor + indent + marker))
		b.WriteString(iconStyle.Render(icon))
		b.WriteString(style.Render(" " + title))
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// truncateRunes обрезает строку до max рун, добавляя «…».
func truncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	if max == 1 {
		return "…"
	}
	return string(r[:max-1]) + "…"
}
