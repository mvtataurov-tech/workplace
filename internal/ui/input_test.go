package ui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/stretchr/testify/assert"
)

// typeString печатает строку посимвольно через Update чат-панели —
// так же, как это делает терминал при наборе текста.
func typeString(t *testing.T, c ChatModel, s string) ChatModel {
	t.Helper()
	for _, r := range []rune(s) {
		var cmd tea.Cmd
		c, cmd = c.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		assert.Nil(t, cmd, "печатаемый символ не должен запускать команд")
	}
	return c
}

// TestChatCyrillicInput — ввод на русской раскладке (регрессия:
// раньше проверка была в байтах, и кириллица отбрасывалась).
func TestChatCyrillicInput(t *testing.T) {
	c := NewChatPanel(nil)

	c = typeString(t, c, "утверждаю")
	assert.Equal(t, "утверждаю", c.InputText())

	// Команды с пробелами и кириллицей.
	c = NewChatPanel(nil)
	c = typeString(t, c, "собрать make build")
	assert.Equal(t, "собрать make build", c.InputText())
}

// TestChatMixedLayoutInput — смешанная раскладка в одном слове.
func TestChatMixedLayoutInput(t *testing.T) {
	c := NewChatPanel(nil)

	c = typeString(t, c, "ci Собрать: make deploy")
	assert.Equal(t, "ci Собрать: make deploy", c.InputText())
}

// TestChatOtherUnicode — символы других раскладок и юникода.
func TestChatOtherUnicode(t *testing.T) {
	c := NewChatPanel(nil)

	c = typeString(t, c, "straße äöü 日本")
	assert.Equal(t, "straße äöü 日本", c.InputText())
}

// TestChatControlCharsIgnored — control-символы (< 0x20) не попадают
// в ввод; пробел (0x20) — попадает.
func TestChatControlCharsIgnored(t *testing.T) {
	c := NewChatPanel(nil)

	// Control-символ \x01 как KeyRunes.
	c, _ = c.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'\x01'}})
	assert.Empty(t, c.InputText())

	// Пробел сохраняется.
	c = typeString(t, c, "а б")
	assert.Equal(t, "а б", c.InputText())
}

// TestChatSpecialKeysNotInserted — служебные клавиши bubbletea
// («up», «enter» и т.п.) не вставляются в строку ввода.
func TestChatSpecialKeysNotInserted(t *testing.T) {
	c := NewChatPanel(nil)

	for _, key := range []string{"up", "down", "tab", "backspace"} {
		// Backspace на пустом вводе — no-op; остальные не печатаемые.
		var cmd tea.Cmd
		c, cmd = c.Update(tea.KeyMsg{Type: tea.KeyRunes})
		_ = cmd
		break // KeyRunes без рун → пустая строка → игнор
	}

	// Прямая проверка isPrintableKey.
	assert.False(t, isPrintableKey("up"))
	assert.False(t, isPrintableKey("enter"))
	assert.False(t, isPrintableKey(""))
	assert.True(t, isPrintableKey("а"))
	assert.True(t, isPrintableKey("a"))
	assert.True(t, isPrintableKey(" "))
	assert.False(t, isPrintableKey("\x01"))
}

// TestChatInputLimit — лимит maxInputRunes не превышает длину ввода.
func TestChatInputLimit(t *testing.T) {
	c := NewChatPanel(nil)

	long := strings.Repeat("я", maxInputRunes+50)
	c = typeString(t, c, long)

	assert.Equal(t, maxInputRunes, len([]rune(c.InputText())))
}
