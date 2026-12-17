package ui

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestIsHelpCommand — распознавание команд справки.
func TestIsHelpCommand(t *testing.T) {
	for _, input := range []string{"help", "HELP", ":help", "?", "справка", "  help  "} {
		assert.True(t, isHelpCommand(input), "input: %q", input)
	}

	for _, input := range []string{"helper", "build", "утверждаю", "ci", ""} {
		assert.False(t, isHelpCommand(input), "input: %q", input)
	}
}

// TestHelpText — справка содержит ключевые команды.
func TestHelpText(t *testing.T) {
	text := helpText()
	for _, want := range []string{"Tab", "утверждаю", "build", "ci", "Esc"} {
		assert.Contains(t, text, want)
	}
}

// TestParseCICommand — разбор chat-команды «ci».
func TestParseCICommand(t *testing.T) {
	steps, ok := parseCICommand("ci")
	assert.True(t, ok)
	assert.Equal(t, "", steps) // диалог

	steps, ok = parseCICommand(":ci")
	assert.True(t, ok)
	assert.Equal(t, "", steps)

	steps, ok = parseCICommand("ci Build: go build ./... ; Test: go test ./...")
	assert.True(t, ok)
	assert.Equal(t, "Build: go build ./... ; Test: go test ./...", steps)

	_, ok = parseCICommand("сборка")
	assert.False(t, ok)

	_, ok = parseCICommand("circle") // не путать с «ci»
	assert.False(t, ok)
}

// TestHelpPanel — справка содержит клавиши и их описание.
func TestHelpPanel(t *testing.T) {
	help := NewHelpPanel(DefaultKeymap())

	content := help.Render()
	assert.Contains(t, content, "ctrl+s")
	assert.Contains(t, content, "Сохранить")
}

// TestHelpPanelSections — все горячие клавиши, этап и команды чата.
func TestHelpPanelSections(t *testing.T) {
	km := DefaultKeymap()
	help := NewHelpPanel(km)
	help.SetStage("Architecture")

	content := help.Render()
	for _, b := range km.Bindings() {
		assert.Contains(t, content, b.Key, b.Action)
		assert.Contains(t, content, b.Description, b.Action)
	}
	assert.Contains(t, content, "Текущий этап: Architecture")
	assert.Contains(t, content, StageDescription("Architecture"))
	for _, cmd := range []string{"/approve", "/build", "/deploy"} {
		assert.Contains(t, content, cmd)
	}
}

// TestHelpPanelCustomKeymap — справка показывает переназначенные клавиши.
func TestHelpPanelCustomKeymap(t *testing.T) {
	km, err := DefaultKeymap().WithOverrides(map[string]string{"save": "ctrl+k"})
	require.NoError(t, err)

	content := NewHelpPanel(km).Render()
	assert.Contains(t, content, "ctrl+k")
	assert.NotContains(t, content, "ctrl+s")
}

func TestStageDescriptions(t *testing.T) {
	for _, stage := range NewSidebar([]string{"Epic", "Requirements", "Architecture", "Features", "Stories", "Implementation", "Build"}).stages {
		assert.NotEqual(t, "Описание этапа недоступно.", StageDescription(stage), stage)
	}
	assert.Equal(t, "Описание этапа недоступно.", StageDescription("?"))
}

// TestHelpPanelViewFitsHeight — окно вписывается в высоту и прокручивается.
func TestHelpPanelViewFitsHeight(t *testing.T) {
	help := NewHelpPanel(DefaultKeymap())
	help.SetStage("Epic")

	full := help.View(100, 100)
	small := help.View(100, 12)
	assert.Less(t, strings.Count(small, "\n"), strings.Count(full, "\n"))
	assert.LessOrEqual(t, strings.Count(small, "\n")+1, 12)

	first := help.View(100, 12)
	help.Scroll(5)
	assert.NotEqual(t, first, help.View(100, 12))

	help.Scroll(-1000)
	assert.Equal(t, first, help.View(100, 12), "прокрутка не уходит выше начала")

	help.Scroll(1000)
	help.View(100, 12) // клампится до конца
	assert.LessOrEqual(t, help.offset, len(strings.Split(help.Render(), "\n")))
}

// TestHelpTextIncludesKeymap — chat-справка тоже учитывает клавиши.
func TestHelpTextIncludesKeymap(t *testing.T) {
	text := helpTextFor(DefaultKeymap())
	assert.Contains(t, text, "ctrl+s")
	assert.Contains(t, text, "/deploy")
}
