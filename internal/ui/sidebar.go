package ui

import (
	"strings"

	"github.com/charmbracelet/lipgloss"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// SidebarWidth — фиксированная ширина сайдбара в символах.
const SidebarWidth = 30

// SidebarInnerWidth — ширина содержимого сайдбара (без внутренних отступов).
const SidebarInnerWidth = SidebarWidth - 4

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

	// statusApprovedStyle — иконка утверждённого этапа (зелёная).
	statusApprovedStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color("#9ece6a"))

	// statusReviewStyle — иконка этапа на ревью (жёлтая).
	statusReviewStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color("#e0af68"))
)

// SidebarModel — левый сайдбар со списком этапов и их статусами.
type SidebarModel struct {
	stages []string // список этапов
	extra  string   // дополнительная секция под этапами (дерево задач)
}

// WithExtra возвращает копию сайдбара с дополнительной секцией
// (дерево задач), которая выводится под списком этапов.
func (s SidebarModel) WithExtra(extra string) SidebarModel {
	s.extra = extra
	return s
}

// NewSidebar создаёт сайдбар с указанными этапами.
func NewSidebar(stages []string) SidebarModel {
	return SidebarModel{stages: stages}
}

// stageStatusIcon возвращает иконку и стиль статуса этапа:
// ✓ — approved, ◑ — review, ○ — draft.
func stageStatusIcon(status domain.Status) (string, lipgloss.Style) {
	switch status {
	case domain.Approved:
		return "✓", statusApprovedStyle
	case domain.Review:
		return "◑", statusReviewStyle
	default:
		return "○", focusStyle // тусклая иконка черновика
	}
}

// View отрисовывает сайдбар.
//
// Параметры:
//   - current — индекс выбранного этапа;
//   - focused — находится ли фокус на сайдбаре;
//   - statuses — статусы этапов (в порядке s.stages); если короче списка,
//     этапы без статуса показываются как draft.
func (s SidebarModel) View(current int, focused bool, statuses []domain.Status) string {
	var b strings.Builder

	// Заголовок панели.
	b.WriteString(titleStyle.Render("Этапы"))
	b.WriteString("\n\n")

	// Список этапов: маркер выбора + иконка статуса.
	for i, stage := range s.stages {
		cursor := "  " // отступ для невыбранных пунктов
		style := itemStyle

		if i == current {
			cursor = "▸ " // маркер выбранного этапа
			style = selectedStyle
		}

		// Иконка статуса этапа.
		icon, iconStyle := stageStatusIcon(domain.Draft)
		if i < len(statuses) {
			icon, iconStyle = stageStatusIcon(statuses[i])
		}

		b.WriteString(style.Render(cursor + stage))
		b.WriteString(" ")
		b.WriteString(iconStyle.Render(icon))
		b.WriteString("\n")
	}

	// Дополнительная секция (дерево задач).
	if s.extra != "" {
		b.WriteString("\n")
		b.WriteString(s.extra)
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
