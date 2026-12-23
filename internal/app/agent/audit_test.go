package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// --- AGENT-SEC-06: аудит и логирование -------------------------------------------

func TestAuditLog_SecretsMasked(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "logs", "agent-audit.log") // каталог создаётся автоматически
	l, err := NewAuditLogger(path)
	require.NoError(t, err)
	defer l.Close()

	skKey := "sk-" + strings.Repeat("A1b2C3", 10) // sk- + 60 символов
	ghpToken := "ghp_" + strings.Repeat("x", 36)

	entry := AuditEntry{
		Timestamp:  time.Now().UTC(),
		SessionID:  "sess-1",
		Iteration:  1,
		ToolName:   "shell_exec",
		Risk:       RiskHigh,
		Approved:   true,
		ApprovedBy: "user",
		Duration:   250 * time.Millisecond,
		Args: map[string]any{
			"command": "curl -H 'Authorization: Bearer " + ghpToken + "' https://api.example.com -H 'x-key: " + skKey + "'",
		},
		Result: "accepted with key " + skKey,
	}
	require.NoError(t, l.Log(entry))

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	content := string(data)

	// Секреты не попадают в лог.
	assert.NotContains(t, content, skKey)
	assert.NotContains(t, content, ghpToken)
	// Маскировка применена.
	assert.Contains(t, content, "***")

	// Валидная JSON-строка с duration_ms и risk строкой.
	var out map[string]any
	require.NoError(t, json.Unmarshal(data, &out))
	assert.Equal(t, float64(250), out["duration_ms"])
	assert.Equal(t, "high", out["risk"])
	assert.Equal(t, "sess-1", out["session_id"])

	// Права на файл: 0600.
	st, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), st.Mode().Perm())
}

func TestAuditLog_Rotation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agent-audit.log")
	limit := int64(512)

	l, err := NewAuditLoggerWithLimit(path, limit)
	require.NoError(t, err)

	big := strings.Repeat("payload-", 40) // ~320 байт на запись → ротация на второй записи
	for i := 0; i < 10; i++ {
		e := AuditEntry{
			Timestamp:  time.Now().UTC(),
			ToolName:   "shell_exec",
			Risk:       RiskHigh,
			Approved:   true,
			ApprovedBy: "auto",
			Args:       map[string]any{"command": big},
			Result:     "ok",
		}
		require.NoError(t, l.Log(e))
	}
	require.NoError(t, l.Close())

	// Хотя бы один архив создан.
	archives, err := filepath.Glob(path + ".*")
	require.NoError(t, err)
	assert.NotEmpty(t, archives, "ожидался хотя бы один архив после ротации")

	// Активный лог не разросся сверх лимита (допускается одна «непоместившаяся» запись).
	cur, err := os.Stat(path)
	require.NoError(t, err)
	assert.Less(t, cur.Size(), limit+1024)

	// Все файлы — валидные JSON-строки.
	for _, f := range append(archives, path) {
		data, err := os.ReadFile(f)
		require.NoError(t, err)
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			if line == "" {
				continue
			}
			assert.True(t, json.Valid([]byte(line)), "невалидная строка в %s", f)
		}
	}
}

func TestAuditLog_AppendOnlyAndSize(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agent-audit.log")
	l, err := NewAuditLogger(path)
	require.NoError(t, err)
	defer l.Close()

	for i := 0; i < 3; i++ {
		require.NoError(t, l.Log(AuditEntry{
			Timestamp: time.Now().UTC(), ToolName: "file_read", Risk: RiskSafe,
			Approved: true, ApprovedBy: "auto", Result: "ok",
		}))
	}

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	assert.Len(t, lines, 3) // append-only: записи не теряются
	assert.Equal(t, int64(len(data)), l.Size())
}
