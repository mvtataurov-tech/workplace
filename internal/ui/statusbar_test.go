package ui

import (
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/stretchr/testify/assert"
)

func TestStatusBarIndicators(t *testing.T) {
	bar := RenderStatusBar(StatusInfo{
		Branch: "feature/story_001", Model: "gpt-4o", Theme: "dark", Help: "?",
	}, 120)

	assert.Contains(t, bar, "feature/story_001")
	assert.Contains(t, bar, "gpt-4o")
	assert.Contains(t, bar, "тема: dark")
	assert.Contains(t, bar, "✓ сохранено")
	assert.NotContains(t, bar, "не сохранено")
	assert.Contains(t, bar, "? — справка")
	assert.Equal(t, 120, lipgloss.Width(bar))
}

func TestStatusBarDirtyAndNotice(t *testing.T) {
	bar := RenderStatusBar(StatusInfo{Branch: "main", Dirty: true, Notice: "тема: light", Help: "?"}, 120)

	assert.Contains(t, bar, "● не сохранено")
	assert.Contains(t, bar, "тема: light")
	assert.NotContains(t, bar, "справка", "сообщение вытесняет подсказку")
}

func TestStatusBarPlaceholders(t *testing.T) {
	bar := RenderStatusBar(StatusInfo{}, 100)
	assert.Contains(t, bar, "⎇ — ")
	assert.Contains(t, bar, "модель: —")
}

func TestStatusBarNeverWiderThanTerminal(t *testing.T) {
	info := StatusInfo{Branch: "feature/очень-длинное-имя-ветки", Model: "model-with-long-name", Theme: "high-contrast", Dirty: true, Notice: "сообщение", Help: "?"}
	for w := 1; w <= 120; w += 7 {
		assert.LessOrEqual(t, lipgloss.Width(RenderStatusBar(info, w)), w, "width=%d", w)
	}
}
