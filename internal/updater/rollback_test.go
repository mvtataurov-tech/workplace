package updater

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// rollbackEnv — временный бинарник и Updater с журналом в буфер.
func rollbackEnv(t *testing.T) (target string, u *Updater, logBuf *bytes.Buffer) {
	t.Helper()
	target = filepath.Join(t.TempDir(), "workplace")
	require.NoError(t, os.WriteFile(target, []byte("новый бинарник"), 0o755))
	logBuf = &bytes.Buffer{}
	u = New(Options{
		TargetPath: target,
		Logger:     slog.New(slog.NewTextHandler(logBuf, nil)),
	})
	return target, u, logBuf
}

func writeTestMarker(t *testing.T, target string, m pendingUpdate) {
	t.Helper()
	data, err := json.Marshal(m)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(target+markerSuffix, data, 0o644))
}

func TestCheckStartupNoMarker(t *testing.T) {
	_, u, _ := rollbackEnv(t)
	st, err := u.CheckStartup()
	require.NoError(t, err)
	assert.Nil(t, st)
}

func TestCheckStartupFirstRun(t *testing.T) {
	target, u, _ := rollbackEnv(t)
	writeTestMarker(t, target, pendingUpdate{OldVersion: "1.0.0", NewVersion: "1.1.0"})

	st, err := u.CheckStartup()
	require.NoError(t, err)
	require.NotNil(t, st)
	assert.True(t, st.PendingUpdate)
	assert.False(t, st.RolledBack)
	assert.Equal(t, "1.0.0", st.OldVersion)
	assert.Equal(t, "1.1.0", st.NewVersion)

	// Попытка запуска зафиксирована в маркере.
	data, err := os.ReadFile(target + markerSuffix)
	require.NoError(t, err)
	var m pendingUpdate
	require.NoError(t, json.Unmarshal(data, &m))
	assert.Equal(t, 1, m.Attempts)
}

func TestConfirmStartup(t *testing.T) {
	target, u, _ := rollbackEnv(t)
	writeTestMarker(t, target, pendingUpdate{OldVersion: "1.0.0", NewVersion: "1.1.0", Attempts: 1})
	require.NoError(t, os.WriteFile(target+".old", []byte("старый бинарник"), 0o755))

	require.NoError(t, u.ConfirmStartup())
	assert.NoFileExists(t, target+markerSuffix)
	assert.NoFileExists(t, target+".old")
	// Повторный вызов без маркера безопасен.
	require.NoError(t, u.ConfirmStartup())
}

func TestCheckStartupRollbackAfterFailedRun(t *testing.T) {
	target, u, logBuf := rollbackEnv(t)
	oldContent := []byte("старый бинарник v1.0.0")
	require.NoError(t, os.WriteFile(target+".old", oldContent, 0o755))
	// Attempts=1: прошлый запуск новой версии не подтвердил инициализацию.
	writeTestMarker(t, target, pendingUpdate{OldVersion: "1.0.0", NewVersion: "1.1.0", Attempts: 1})

	st, err := u.CheckStartup()
	require.NoError(t, err)
	require.NotNil(t, st)
	assert.True(t, st.RolledBack)
	assert.Equal(t, "1.0.0", st.OldVersion)
	assert.Equal(t, "1.1.0", st.NewVersion)

	// .old восстановлен на место, новый бинарник замещён, маркер удалён.
	got, err := os.ReadFile(target)
	require.NoError(t, err)
	assert.Equal(t, oldContent, got)
	assert.NoFileExists(t, target+".old")
	assert.NoFileExists(t, target+markerSuffix)

	// Ошибка записана в лог.
	assert.Contains(t, logBuf.String(), "level=ERROR")
	assert.Contains(t, logBuf.String(), "откат")
}

func TestCheckStartupRollbackMissingOld(t *testing.T) {
	target, u, logBuf := rollbackEnv(t)
	writeTestMarker(t, target, pendingUpdate{OldVersion: "1.0.0", NewVersion: "1.1.0", Attempts: 1})

	_, err := u.CheckStartup()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "резервный бинарник недоступен")
	assert.Contains(t, logBuf.String(), "откат обновления не удался")
	// Маркер сохранён: откат можно повторить после появления .old.
	assert.FileExists(t, target+markerSuffix)
}

func TestCheckStartupCorruptMarker(t *testing.T) {
	target, u, _ := rollbackEnv(t)
	require.NoError(t, os.WriteFile(target+markerSuffix, []byte("{битый json"), 0o644))

	st, err := u.CheckStartup()
	require.NoError(t, err)
	assert.Nil(t, st)
	assert.NoFileExists(t, target+markerSuffix)
}
