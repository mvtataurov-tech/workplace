package ui

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// writeConfig записывает YAML-конфиг во временную папку.
func writeConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), ".workplace", "config.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
	return path
}

// TestKeymapLoad — загрузка раскладки; файла нет — значения по умолчанию.
func TestKeymapLoad(t *testing.T) {
	keymap := LoadKeymap(".workplace/config.yaml")

	assert.Equal(t, "ctrl+s", keymap.Save)
	assert.Equal(t, "ctrl+enter", keymap.Approve)
}

// TestKeymapDefault — раскладка по умолчанию из задания.
func TestKeymapDefault(t *testing.T) {
	keymap := DefaultKeymap()

	assert.Equal(t, "ctrl+s", keymap.Save)
	assert.Equal(t, "ctrl+enter", keymap.Approve)
	assert.Equal(t, "ctrl+b", keymap.TaskTracker)
	assert.Equal(t, "ctrl+l", keymap.ClearChat)
	assert.Equal(t, "ctrl+r", keymap.Rebuild)
	assert.Equal(t, "?", keymap.Help)
	assert.Equal(t, "esc", keymap.Close)
	assert.NoError(t, keymap.Validate())
}

// TestKeymapLoadFromFile — переопределённые клавиши читаются из конфига,
// остальные остаются по умолчанию.
func TestKeymapLoadFromFile(t *testing.T) {
	path := writeConfig(t, `
theme: light
keybindings:
  save: Ctrl+K
  task_tracker: " ctrl+g "
`)
	keymap := LoadKeymap(path)

	assert.Equal(t, "ctrl+k", keymap.Save, "регистр нормализуется")
	assert.Equal(t, "ctrl+g", keymap.TaskTracker, "пробелы обрезаются")
	assert.Equal(t, "ctrl+enter", keymap.Approve, "не указанное — по умолчанию")
}

// TestKeymapInvalidFallsBack — некорректные клавиши не ломают приложение:
// возвращается раскладка по умолчанию, а LoadConfig сообщает причину.
func TestKeymapInvalidFallsBack(t *testing.T) {
	cases := map[string]string{
		"дубликат":          "keybindings:\n  save: ctrl+b\n  task_tracker: ctrl+b\n",
		"зарезервирована":   "keybindings:\n  save: ctrl+c\n",
		"одиночный символ":  "keybindings:\n  save: s\n",
		"пустая":            "keybindings:\n  save: \"\"\n",
		"неизвестное имя":   "keybindings:\n  savee: ctrl+s\n",
		"испорченный yaml":  "keybindings: [\n",
		"конфликт с ctrl+j": "keybindings:\n  save: ctrl+j\n",
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			path := writeConfig(t, content)

			cfg, err := LoadConfig(path)
			require.Error(t, err)
			assert.Equal(t, DefaultKeymap(), cfg.Keymap)
			assert.Equal(t, DefaultKeymap(), LoadKeymap(path))
		})
	}
}

// TestKeymapHelpAllowsSingleChar — «?» допустим для справки.
func TestKeymapHelpAllowsSingleChar(t *testing.T) {
	km, err := DefaultKeymap().WithOverrides(map[string]string{"help": "F1"})
	require.NoError(t, err)
	assert.Equal(t, "f1", km.Help)

	km, err = DefaultKeymap().WithOverrides(map[string]string{"help": "h"})
	require.NoError(t, err)
	assert.Equal(t, "h", km.Help)
}

func TestNormalizeKey(t *testing.T) {
	assert.Equal(t, "ctrl+s", NormalizeKey("Ctrl+S"))
	assert.Equal(t, "ctrl+s", NormalizeKey(" control + s "))
	assert.Equal(t, "esc", NormalizeKey("Escape"))
	assert.Equal(t, "ctrl+enter", NormalizeKey("Ctrl+Return"))
	assert.Equal(t, "?", NormalizeKey("?"))
}

// TestKeymapMatchesCtrlEnterAlias — Ctrl+Enter приходит из терминала как ctrl+j.
func TestKeymapMatchesCtrlEnterAlias(t *testing.T) {
	km := DefaultKeymap()

	assert.True(t, km.Matches(ActionApprove, "ctrl+enter"))
	assert.True(t, km.Matches(ActionApprove, "ctrl+j"))
	assert.False(t, km.Matches(ActionApprove, "enter"), "обычный Enter не утверждает этап")
	assert.False(t, km.Matches(ActionSave, "ctrl+j"))

	action, ok := km.ActionFor("ctrl+b")
	assert.True(t, ok)
	assert.Equal(t, ActionTaskTracker, action)

	_, ok = km.ActionFor("ctrl+z")
	assert.False(t, ok)
}

func TestKeymapBindingsComplete(t *testing.T) {
	bindings := DefaultKeymap().Bindings()
	require.Len(t, bindings, len(actions))
	for _, b := range bindings {
		assert.NotEmpty(t, b.Key, b.Action)
		assert.NotEmpty(t, b.Description, b.Action)
	}
}
