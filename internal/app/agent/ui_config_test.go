//go:build !skip_uiconfig_dup

package agent

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeFileForTest(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

func TestLoadAgentUIConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, writeFileForTest(path, []byte(`
agent:
  ui:
    tui:
      show_thoughts: true
      show_tool_calls: false
      sound_notification: true
    web:
      cors_origins: ["http://localhost:3000"]
      stream_keepalive: 45s
    notifications:
      enabled: true
      webhook_url: "https://hooks.example.com/abc"
`)))

	cfg, err := LoadAgentUIConfig(path)
	require.NoError(t, err)
	assert.True(t, cfg.TUI.ShowThoughts)
	assert.False(t, cfg.TUI.ShowToolCalls)
	assert.True(t, cfg.TUI.SoundNotification)
	assert.Equal(t, []string{"http://localhost:3000"}, cfg.Web.CORSCOrigins)
	assert.Equal(t, 45*time.Second, cfg.Web.StreamKeepalive)
	require.NotNil(t, cfg.Notifications.WebhookURL)
	assert.Equal(t, "https://hooks.example.com/abc", cfg.Notifications.WebhookURL)
}

func TestLoadAgentUIConfigDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, writeFileForTest(path, []byte("agent: {}\n")))

	cfg, err := LoadAgentUIConfig(path)
	require.NoError(t, err)
	assert.Equal(t, DefaultStreamKeepalive, cfg.Web.StreamKeepalive)

	def := DefaultAgentUIConfig()
	assert.True(t, def.TUI.ShowThoughts)
	assert.True(t, def.TUI.ShowToolCalls)
	assert.True(t, def.TUI.SoundNotification)
}
