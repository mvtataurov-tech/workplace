package ui

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoadConfigMissingFile(t *testing.T) {
	cfg, err := LoadConfig(filepath.Join(t.TempDir(), "нет.yaml"))
	require.NoError(t, err)
	assert.Equal(t, DefaultConfig(), cfg)

	cfg, err = LoadConfig("")
	require.NoError(t, err)
	assert.Equal(t, DarkTheme, cfg.Theme)
}

func TestLoadConfigThemeAndKeys(t *testing.T) {
	path := writeConfig(t, "theme: high-contrast\nkeybindings:\n  approve: ctrl+enter\n  rebuild: ctrl+u\n")

	cfg, err := LoadConfig(path)
	require.NoError(t, err)
	assert.Equal(t, HighContrastTheme, cfg.Theme)
	assert.Equal(t, "ctrl+u", cfg.Keymap.Rebuild)
	assert.Equal(t, "ctrl+s", cfg.Keymap.Save)
}

func TestLoadConfigUnknownThemeKeepsKeys(t *testing.T) {
	path := writeConfig(t, "theme: neon\nkeybindings:\n  save: ctrl+k\n")

	cfg, err := LoadConfig(path)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "neon")
	assert.Equal(t, DarkTheme, cfg.Theme, "неизвестная тема → dark")
	assert.Equal(t, "ctrl+k", cfg.Keymap.Save, "корректные клавиши сохраняются")
}

func TestLoadConfigEmptyFile(t *testing.T) {
	cfg, err := LoadConfig(writeConfig(t, ""))
	require.NoError(t, err)
	assert.Equal(t, DefaultConfig(), cfg)
}
