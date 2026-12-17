package ui

import (
	"strings"

	"github.com/charmbracelet/lipgloss"
)

// SidebarWidth — фиксированная ширина сайдбара в символах.
const SidebarWidth = 24

var (
	// sidebarStyle — рамка и фон левого сайдбара.
	sidebarStyle = lipgloss.NewStyle().
		Width(SidebarWidth).
		Padding(1, 2).
		Background(bgColor).
		Foreground(fgColor).
		BorderRight(true).
		BorderForeground(lipgloss.Color("#444444"))

	// selectedStyle — выделенный (текущий) этап.
	selectedStyle = lipgloss.NewStyle().
		Bold(true).
		Foreground(accentColor)

	// itemStyle — обычный пункт списка.
	itemStyle = lipgloss.NewStyle()
)

// SidebarModel — левый сайдбар со списком этапов.
type SidebarModel struct {
	stages []string // список этапов
}

// NewSidebar создаёт сайдбар с указанными этапами.
func NewSidebar(stages []string) SidebarModel {
	return SidebarModel{stages: stages}
}

// View отрисовывает сайдбар.
//
// Параметры:
//   - current — индекс выбранного этапа;
//   - focused — находится ли фокус на сайдбаре.
func (s SidebarModel) View(current int, focused bool) string {
	var b strings.Builder

	// Заголовок панели.
	b.WriteString(titleStyle.Render("Этапы"))
	b.WriteString("\n\n")

	// Список этапов с маркером у выбранного пункта.
	for i, stage := range s.stages {
		cursor := "  " // отступ для невыбранных пунктов
		style := itemStyle

		if i == current {
			cursor = "▸ " // маркер выбранного этапа
			style = selectedStyle
		}

		b.WriteString(style.Render(cursor + stage))
		b.WriteString("\n")
	}

	// Индикатор фокуса внизу панели.
	b.WriteString("\n")
	if focused {
		b.WriteString(focusStyle.Render("[фокус: Tab]"))
	} else {
		b.WriteString(focusStyle.Render("Esc — выход"))
	}

	return sidebarStyle.Render(b.String())
}
