package ui

import (
	"fmt"
	"sort"
	"strings"

	"github.com/charmbracelet/lipgloss"
)

// Theme — цветовая схема интерфейса. Все стили пакета строятся из
// палитры темы в ApplyTheme, поэтому смена темы меняет весь интерфейс.
type Theme struct {
	Name  string // идентификатор для конфига: dark, light, high-contrast
	Label string // название для отображения

	Bg      lipgloss.Color // фон приложения
	Fg      lipgloss.Color // основной текст
	Accent  lipgloss.Color // акцент: заголовки, выделение, рамка в фокусе
	Border  lipgloss.Color // рамки панелей без фокуса
	Muted   lipgloss.Color // приглушённый текст: подсказки, draft
	Success lipgloss.Color // успех, утверждено, done
	Warning lipgloss.Color // предупреждение, review, in_progress
	Error   lipgloss.Color // ошибка, stderr

	StatusBg lipgloss.Color // фон статус-бара
	StatusFg lipgloss.Color // текст статус-бара
}

// Встроенные темы.
var (
	// DarkTheme — тёмная тема (по умолчанию).
	DarkTheme = Theme{
		Name: "dark", Label: "Тёмная",
		Bg: "#2b2b2b", Fg: "#ffffff", Accent: "#7aa2f7", Border: "#444444",
		Muted: "#808080", Success: "#9ece6a", Warning: "#e0af68", Error: "#f7768e",
		StatusBg: "#1f1f1f", StatusFg: "#c0caf5",
	}

	// LightTheme — светлая тема.
	LightTheme = Theme{
		Name: "light", Label: "Светлая",
		Bg: "#fafafa", Fg: "#1f2328", Accent: "#1a56db", Border: "#b0b7c3",
		Muted: "#6e7781", Success: "#1a7f37", Warning: "#9a6700", Error: "#cf222e",
		StatusBg: "#e4e8ee", StatusFg: "#1f2328",
	}

	// HighContrastTheme — высококонтрастная тема: чёрный фон, белый и
	// жёлтый текст, яркие цвета статусов.
	HighContrastTheme = Theme{
		Name: "high-contrast", Label: "Высокий контраст",
		Bg: "#000000", Fg: "#ffffff", Accent: "#ffff00", Border: "#ffffff",
		Muted: "#c8c8c8", Success: "#00ff00", Warning: "#ffff00", Error: "#ff6666",
		StatusBg: "#ffffff", StatusFg: "#000000",
	}
)

// DefaultThemeName — тема по умолчанию.
const DefaultThemeName = "dark"

// Themes возвращает встроенные темы в порядке переключения.
func Themes() []Theme {
	return []Theme{DarkTheme, LightTheme, HighContrastTheme}
}

// ThemeNames возвращает имена встроенных тем.
func ThemeNames() []string {
	names := make([]string, 0, 3)
	for _, t := range Themes() {
		names = append(names, t.Name)
	}
	return names
}

// ParseTheme находит тему по имени (регистр и «_»/«-» не важны,
// допускается «highcontrast»). Пустое имя — тема по умолчанию.
func ParseTheme(name string) (Theme, error) {
	n := strings.ToLower(strings.TrimSpace(name))
	n = strings.NewReplacer("_", "-", " ", "-").Replace(n)
	if n == "" {
		return DarkTheme, nil
	}
	if n == "highcontrast" || n == "hc" {
		n = HighContrastTheme.Name
	}
	for _, t := range Themes() {
		if t.Name == n {
			return t, nil
		}
	}
	valid := ThemeNames()

	sort.Strings(valid)
	return DarkTheme, fmt.Errorf("ui: неизвестная тема %q (доступны: %s)", name, strings.Join(valid, ", "))
}

// NextTheme возвращает тему, следующую за текущей по кругу.
func NextTheme(current Theme) Theme {
	all := Themes()
	for i := range all {
		if all[i].Name == current.Name {
			return all[(i+1)%len(all)]
		}
	}
	return all[0]
}

// Палитра текущей темы. Переменные переустанавливаются в ApplyTheme.
var (
	bgColor      lipgloss.Color
	fgColor      lipgloss.Color
	accentColor  lipgloss.Color
	borderColor  lipgloss.Color
	mutedColor   lipgloss.Color
	successColor lipgloss.Color
	warningColor lipgloss.Color
	errorColor   lipgloss.Color
)

// Стили текущей темы.
var (
	appStyle   lipgloss.Style // общий стиль приложения
	titleStyle lipgloss.Style // заголовки панелей
	focusStyle lipgloss.Style // подпись индикатора фокуса

	chatBorderStyle     lipgloss.Style // рамка чата без фокуса
	chatFocusedStyle    lipgloss.Style // рамка чата в фокусе
	inputStyle          lipgloss.Style // строка ввода
	messageStyle        lipgloss.Style // текст сообщения
	userLabelStyle      lipgloss.Style // метка «Вы»
	assistantLabelStyle lipgloss.Style // метка «AI»
	hintStyle           lipgloss.Style // подсказки и индикаторы

	sidebarStyle        lipgloss.Style // сайдбар
	selectedStyle       lipgloss.Style // выбранный пункт
	itemStyle           lipgloss.Style // обычный пункт
	statusApprovedStyle lipgloss.Style // этап утверждён
	statusReviewStyle   lipgloss.Style // этап на ревью

	stderrLineStyle  lipgloss.Style // строки stderr
	okLineStyle      lipgloss.Style // успешная сборка
	failLineStyle    lipgloss.Style // ошибка сборки
	runningLineStyle lipgloss.Style // сборка выполняется

	taskDraftStyle      lipgloss.Style // draft — серый
	taskInProgressStyle lipgloss.Style // in_progress — жёлтый
	taskDoneStyle       lipgloss.Style // done — зелёный

	statusBarStyle      lipgloss.Style // статус-бар
	statusBarAccent     lipgloss.Style // выделенный элемент статус-бара
	statusBarDirtyStyle lipgloss.Style // индикатор несохранённых изменений

	modalStyle      lipgloss.Style // рамка модального окна справки
	modalTitleStyle lipgloss.Style // заголовки секций справки
	modalKeyStyle   lipgloss.Style // клавиши в справке

	historyHintStyle lipgloss.Style // заглушка усечённой истории чата (faint)
)

// currentTheme — применённая в данный момент тема.
var currentTheme = DarkTheme

func init() { ApplyTheme(DarkTheme) }

// CurrentTheme возвращает применённую тему.
func CurrentTheme() Theme { return currentTheme }

// ApplyTheme применяет тему: перестраивает палитру и все стили пакета.
// Вызывается из горутины Update bubbletea (одна на приложение).
func ApplyTheme(t Theme) {
	currentTheme = t

	bgColor, fgColor, accentColor, borderColor = t.Bg, t.Fg, t.Accent, t.Border
	mutedColor, successColor, warningColor, errorColor = t.Muted, t.Success, t.Warning, t.Error

	fg := lipgloss.NewStyle().Foreground(t.Fg)

	appStyle = lipgloss.NewStyle().Background(t.Bg).Foreground(t.Fg)
	titleStyle = lipgloss.NewStyle().Bold(true).Foreground(t.Accent)
	focusStyle = lipgloss.NewStyle().Foreground(t.Muted)

	chatBorderStyle = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(t.Border)
	chatFocusedStyle = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(t.Accent)
	inputStyle = lipgloss.NewStyle().Bold(true)
	messageStyle = lipgloss.NewStyle()
	userLabelStyle = fg.Bold(true)
	assistantLabelStyle = lipgloss.NewStyle().Bold(true).Foreground(t.Accent)
	hintStyle = lipgloss.NewStyle().Foreground(t.Muted)

	// Заглушка «⋮ Показаны последние N сообщений…» — приглушённый faint-текст.
	historyHintStyle = lipgloss.NewStyle().Foreground(t.Muted).Faint(true)

	sidebarStyle = lipgloss.NewStyle().
		Width(SidebarWidth).
		Padding(1, 2).
		Background(t.Bg).
		Foreground(t.Fg).
		BorderRight(true).
		BorderForeground(t.Border)
	selectedStyle = lipgloss.NewStyle().Bold(true).Foreground(t.Accent)
	itemStyle = lipgloss.NewStyle()
	statusApprovedStyle = lipgloss.NewStyle().Foreground(t.Success)
	statusReviewStyle = lipgloss.NewStyle().Foreground(t.Warning)

	stderrLineStyle = lipgloss.NewStyle().Foreground(t.Error)
	okLineStyle = lipgloss.NewStyle().Foreground(t.Success)
	failLineStyle = lipgloss.NewStyle().Foreground(t.Error)
	runningLineStyle = lipgloss.NewStyle().Bold(true).Foreground(t.Accent)

	taskDraftStyle = lipgloss.NewStyle().Foreground(t.Muted)
	taskInProgressStyle = lipgloss.NewStyle().Foreground(t.Warning)
	taskDoneStyle = lipgloss.NewStyle().Foreground(t.Success)

	statusBarStyle = lipgloss.NewStyle().Background(t.StatusBg).Foreground(t.StatusFg)
	statusBarAccent = statusBarStyle.Bold(true)
	statusBarDirtyStyle = lipgloss.NewStyle().Background(t.StatusBg).Foreground(t.Warning).Bold(true)
	if t.Name == HighContrastTheme.Name {
		// На белом статус-баре жёлтый нечитаем — берём чёрный жирный.
		statusBarDirtyStyle = statusBarStyle.Bold(true).Underline(true)
	}
	if t.Name == LightTheme.Name {
		statusBarDirtyStyle = lipgloss.NewStyle().Background(t.StatusBg).Foreground(lipgloss.Color("#8a4b00")).Bold(true)
	}

	modalStyle = lipgloss.NewStyle().
		Border(lipgloss.DoubleBorder()).
		BorderForeground(t.Accent).
		Background(t.Bg).
		Foreground(t.Fg).
		Padding(0, 2)
	modalTitleStyle = lipgloss.NewStyle().Bold(true).Foreground(t.Accent).Background(t.Bg)
	modalKeyStyle = lipgloss.NewStyle().Bold(true).Foreground(t.Warning).Background(t.Bg)
}
