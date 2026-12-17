package ui

import (
	"strings"

	"github.com/charmbracelet/lipgloss"
)

// StatusInfo — данные статус-бара.
type StatusInfo struct {
	Branch string // текущая ветка Git (пусто — не репозиторий)
	Model  string // модель LLM
	Theme  string // имя темы
	Dirty  bool   // есть несохранённые изменения
	Notice string // кратковременное сообщение (результат действия)
	Help   string // клавиша справки
}

// RenderStatusBar отрисовывает статус-бар шириной width: слева ветка,
// модель, тема и индикатор сохранения, справа — сообщение или подсказка.
// Слишком длинная строка обрезается по ширине.
func RenderStatusBar(info StatusInfo, width int) string {
	if width < 1 {
		width = 1
	}

	branch := info.Branch
	if branch == "" {
		branch = "—"
	}
	model := info.Model
	if model == "" {
		model = "—"
	}

	left := []string{
		statusBarAccent.Render(" ⎇ " + branch + " "),
		statusBarStyle.Render(" модель: " + model + " "),
		statusBarStyle.Render(" тема: " + info.Theme + " "),
	}
	if info.Dirty {
		left = append(left, statusBarDirtyStyle.Render(" ● не сохранено "))
	} else {
		left = append(left, statusBarStyle.Render(" ✓ сохранено "))
	}

	right := info.Notice
	if right == "" && info.Help != "" {
		right = info.Help + " — справка"
	}
	rightRendered := ""
	if right != "" {
		rightRendered = statusBarStyle.Render(" " + right + " ")
	}

	leftStr := strings.Join(left, statusBarStyle.Render("│"))
	gap := width - lipgloss.Width(leftStr) - lipgloss.Width(rightRendered)
	if gap < 0 {
		// Не помещается — правую часть отбрасываем, левую обрежет MaxWidth.
		rightRendered = ""
		gap = width - lipgloss.Width(leftStr)
		if gap < 0 {
			gap = 0
		}
	}

	line := leftStr + statusBarStyle.Render(strings.Repeat(" ", gap)) + rightRendered
	return lipgloss.NewStyle().MaxWidth(width).Render(line)
}
