package ui

import (
	"math"
	"strconv"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// useTheme применяет тему на время теста и возвращает тёмную тему после.
func useTheme(t *testing.T, th Theme) {
	t.Helper()
	ApplyTheme(th)
	t.Cleanup(func() { ApplyTheme(DarkTheme) })
}

func TestParseTheme(t *testing.T) {
	for in, want := range map[string]Theme{
		"":              DarkTheme,
		"dark":          DarkTheme,
		" Light ":       LightTheme,
		"high-contrast": HighContrastTheme,
		"high_contrast": HighContrastTheme,
		"HighContrast":  HighContrastTheme,
	} {
		got, err := ParseTheme(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, got, in)
	}

	_, err := ParseTheme("solarized")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "dark")
}

func TestNextThemeCycles(t *testing.T) {
	th := DarkTheme
	var seen []string
	for i := 0; i < 4; i++ {
		th = NextTheme(th)
		seen = append(seen, th.Name)
	}
	assert.Equal(t, []string{"light", "high-contrast", "dark", "light"}, seen)
}

// TestThemeApply — смена темы перестраивает палитру и стили.
func TestThemeApply(t *testing.T) {
	assert.Equal(t, DefaultThemeName, CurrentTheme().Name, "по умолчанию — dark")

	useTheme(t, LightTheme)
	assert.Equal(t, "light", CurrentTheme().Name)
	assert.Equal(t, LightTheme.Bg, bgColor)
	assert.Equal(t, LightTheme.Accent, accentColor)
	assert.Equal(t, LightTheme.Bg, appStyle.GetBackground())
	assert.Equal(t, LightTheme.Success, taskDoneStyle.GetForeground())

	ApplyTheme(HighContrastTheme)
	assert.Equal(t, HighContrastTheme.Accent, accentColor)
	assert.Equal(t, HighContrastTheme.Bg, sidebarStyle.GetBackground())
}

// luminance — относительная яркость цвета «#rrggbb» (WCAG).
func luminance(t *testing.T, c lipgloss.Color) float64 {
	t.Helper()
	hex := string(c)
	require.Len(t, hex, 7, hex)
	ch := func(s string) float64 {
		v, err := strconv.ParseUint(s, 16, 8)
		require.NoError(t, err)
		f := float64(v) / 255
		if f <= 0.03928 {
			return f / 12.92
		}
		return math.Pow((f+0.055)/1.055, 2.4)
	}
	return 0.2126*ch(hex[1:3]) + 0.7152*ch(hex[3:5]) + 0.0722*ch(hex[5:7])
}

func contrast(t *testing.T, a, b lipgloss.Color) float64 {
	la, lb := luminance(t, a), luminance(t, b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

// TestThemeContrast — читаемость: основной текст ≥ 4.5:1 (AA), у темы
// высокого контраста ≥ 7:1 (AAA); акцент и статусы ≥ 3:1.
func TestThemeContrast(t *testing.T) {
	for _, th := range Themes() {
		t.Run(th.Name, func(t *testing.T) {
			min := 4.5
			if th.Name == HighContrastTheme.Name {
				min = 7
			}
			assert.GreaterOrEqual(t, contrast(t, th.Fg, th.Bg), min, "текст")
			assert.GreaterOrEqual(t, contrast(t, th.StatusFg, th.StatusBg), min, "статус-бар")

			for name, c := range map[string]lipgloss.Color{
				"accent": th.Accent, "muted": th.Muted, "success": th.Success,
				"warning": th.Warning, "error": th.Error,
			} {
				assert.GreaterOrEqual(t, contrast(t, c, th.Bg), 3.0, name)
			}
		})
	}
}

// TestThemeAppliedToView — тема действительно меняет отрисовку приложения.
func TestThemeAppliedToView(t *testing.T) {
	prev := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor) // в тестах нет TTY
	t.Cleanup(func() { lipgloss.SetColorProfile(prev) })

	ApplyTheme(DarkTheme)
	dark := titleStyle.Render("Этапы")
	ApplyTheme(LightTheme)
	light := titleStyle.Render("Этапы")
	ApplyTheme(DarkTheme)

	assert.NotEqual(t, dark, light)
}
