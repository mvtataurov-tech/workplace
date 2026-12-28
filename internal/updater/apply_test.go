package updater

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newTarget создаёт временный "бинарник" с содержимым v1.
func newTarget(t *testing.T) (path string, oldContent []byte) {
	t.Helper()
	path = filepath.Join(t.TempDir(), "workplace")
	oldContent = []byte("старый бинарник v1.0.0")
	require.NoError(t, os.WriteFile(path, oldContent, 0o755))
	return path, oldContent
}

func TestApplyUpdateSuccess(t *testing.T) {
	pub, sk := testKeyPair(t)
	target, oldContent := newTarget(t)
	newContent := []byte("новый бинарник v1.1.0")
	name := platformAssetName("workplace")
	srv := newGitHubServer(t, "v1.1.0", []fakeAsset{
		{name, newContent},
		{name + ".minisig", signData(t, sk, newContent)},
	})
	u := New(Options{APIBaseURL: srv.URL, PublicKey: pub, TargetPath: target, CurrentVersion: "v1.0.0"})

	rel, err := u.CheckForUpdate("v1.0.0")
	require.NoError(t, err)
	require.NotNil(t, rel)
	require.NoError(t, u.ApplyUpdate(rel))

	// Бинарник заменён, права сохранены.
	got, err := os.ReadFile(target)
	require.NoError(t, err)
	assert.Equal(t, newContent, got)
	info, err := os.Stat(target)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o755), info.Mode().Perm())

	// Старый бинарник сохранён как .old (не скрытый .workplace.old).
	got, err = os.ReadFile(target + ".old")
	require.NoError(t, err)
	assert.Equal(t, oldContent, got)

	// Маркер отката записан с нулём попыток.
	data, err := os.ReadFile(target + markerSuffix)
	require.NoError(t, err)
	var m pendingUpdate
	require.NoError(t, json.Unmarshal(data, &m))
	assert.Equal(t, "1.0.0", m.OldVersion)
	assert.Equal(t, "1.1.0", m.NewVersion)
	assert.Equal(t, 0, m.Attempts)
	assert.False(t, m.AppliedAt.IsZero())

	// Версия на диске обновлена; повторное применение того же релиза запрещено.
	assert.Equal(t, "1.1.0", u.CurrentVersion())
	assert.Error(t, u.ApplyUpdate(rel))

	// Временные файлы go-update не остались.
	assert.NoFileExists(t, filepath.Join(filepath.Dir(target), ".workplace.new"))
}

func TestApplyUpdateBadSignature(t *testing.T) {
	pub, sk := testKeyPair(t)
	target, oldContent := newTarget(t)
	name := platformAssetName("workplace")
	// Подпись сделана над другими данными — проверка должна провалиться.
	srv := newGitHubServer(t, "v1.1.0", []fakeAsset{
		{name, []byte("подменённый бинарник")},
		{name + ".minisig", signData(t, sk, []byte("другие данные"))},
	})
	u := New(Options{APIBaseURL: srv.URL, PublicKey: pub, TargetPath: target, CurrentVersion: "v1.0.0"})
	rel, err := u.CheckForUpdate("v1.0.0")
	require.NoError(t, err)

	err = u.ApplyUpdate(rel)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "подпись релиза недействительна")

	// Бинарник не тронут, резерв и маркер не созданы.
	got, _ := os.ReadFile(target)
	assert.Equal(t, oldContent, got)
	assert.NoFileExists(t, target+".old")
	assert.NoFileExists(t, target+markerSuffix)
}

func TestApplyUpdateMissingAssets(t *testing.T) {
	pub, sk := testKeyPair(t)
	target, _ := newTarget(t)
	name := platformAssetName("workplace")
	bin := []byte("бинарник")

	t.Run("нет подписи", func(t *testing.T) {
		srv := newGitHubServer(t, "v1.1.0", []fakeAsset{{name, bin}})
		u := New(Options{APIBaseURL: srv.URL, PublicKey: pub, TargetPath: target, CurrentVersion: "v1.0.0"})
		rel, err := u.CheckForUpdate("v1.0.0")
		require.NoError(t, err)
		err = u.ApplyUpdate(rel)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "нет подписи")
	})

	t.Run("нет бинарника для платформы", func(t *testing.T) {
		srv := newGitHubServer(t, "v1.1.0", []fakeAsset{
			{"workplace-plan9-m68k", bin},
			{"workplace-plan9-m68k.minisig", signData(t, sk, bin)},
		})
		u := New(Options{APIBaseURL: srv.URL, PublicKey: pub, TargetPath: target, CurrentVersion: "v1.0.0"})
		rel, err := u.CheckForUpdate("v1.0.0")
		require.NoError(t, err)
		err = u.ApplyUpdate(rel)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "нет ассета")
	})
}

func TestApplyUpdateFailClosedWithoutKey(t *testing.T) {
	_, sk := testKeyPair(t)
	target, _ := newTarget(t)
	name := platformAssetName("workplace")
	bin := []byte("бинарник")
	srv := newGitHubServer(t, "v1.1.0", []fakeAsset{
		{name, bin},
		{name + ".minisig", signData(t, sk, bin)},
	})
	// PublicKey не задан, DefaultPublicKey пуст — обновление запрещено.
	u := New(Options{APIBaseURL: srv.URL, TargetPath: target, CurrentVersion: "v1.0.0"})
	rel, err := u.CheckForUpdate("v1.0.0")
	require.NoError(t, err)
	err = u.ApplyUpdate(rel)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "обновление запрещено")
}

func TestApplyUpdateDowngradeRejected(t *testing.T) {
	target, _ := newTarget(t)
	u := New(Options{TargetPath: target, CurrentVersion: "v2.0.0"})
	err := u.ApplyUpdate(&ReleaseInfo{TagName: "v1.9.9"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "не новее")
}

func TestApplyUpdateNilRelease(t *testing.T) {
	u := New(Options{TargetPath: "/nonexistent"})
	assert.Error(t, u.ApplyUpdate(nil))
}

func TestApplyUpdateDownloadFailure(t *testing.T) {
	pub, sk := testKeyPair(t)
	target, oldContent := newTarget(t)
	name := platformAssetName("workplace")
	bin := []byte("бинарник")
	srv := newGitHubServer(t, "v1.1.0", []fakeAsset{
		{name, bin},
		{name + ".minisig", signData(t, sk, bin)},
	})
	// Ассеты отдаются с ошибкой 500.
	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == latestReleasePath {
			srv.Config.Handler.ServeHTTP(w, r)
			return
		}
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	t.Cleanup(failSrv.Close)
	u := New(Options{APIBaseURL: failSrv.URL, PublicKey: pub, TargetPath: target, CurrentVersion: "v1.0.0"})
	rel, err := u.CheckForUpdate("v1.0.0")
	require.NoError(t, err)
	err = u.ApplyUpdate(rel)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "загрузка бинарника")
	got, _ := os.ReadFile(target)
	assert.Equal(t, oldContent, got)
}
