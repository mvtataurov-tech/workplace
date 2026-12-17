package ui

import (
	"testing"

	"github.com/stretchr/testify/assert"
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
