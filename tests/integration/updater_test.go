//go:build integration

// Интеграционный тест автообновления: настоящие бинарники собираются
// go build, обновление применяется через go-update, подпись проверяется
// go-minisign. Сценарии: успешное обновление; panic новой версии и ошибка
// чтения конфигурации — с проверкой восстановления .old при следующем старте.
package integration

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jedisct1/go-minisign"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/updater"
)

const updaterLatestPath = "/repos/mvtataurov-tech/workplace/releases/latest"

// updaterRepoRoot — корень репозитория (tests/integration → ../..).
func updaterRepoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	require.True(t, ok)
	root, err := filepath.Abs(filepath.Join(filepath.Dir(file), "..", ".."))
	require.NoError(t, err)
	return root
}

// buildUpdaterHelper собирает тестовый бинарник заданной версии и режима.
func buildUpdaterHelper(t *testing.T, root, dir, ver, mode string) string {
	t.Helper()
	out := filepath.Join(dir, "helper-"+strings.ReplaceAll(ver, ".", "-")+"-"+mode)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "build",
		"-ldflags", "-X main.mode="+mode+
			" -X github.com/mvtataurov-tech/workplace/internal/version.Version="+ver,
		"-o", out, "./tests/integration/testdata/updater-helper")
	cmd.Dir = root
	if combined, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("сборка helper %s/%s: %v\n%s", ver, mode, err, combined)
	}
	return out
}

// updaterTestKey — фейковая пара ключей minisign (Ed25519).
func updaterTestKey(t *testing.T) (string, minisign.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	var keyID [8]byte
	_, _ = rand.Read(keyID[:])
	sk := minisign.PrivateKey{SignatureAlgorithm: [2]byte{'E', 'd'}, KeyId: keyID}
	copy(sk.SecretKey[:], priv)
	raw := append([]byte("Ed"), keyID[:]...)
	raw = append(raw, pub...)
	return base64.StdEncoding.EncodeToString(raw), sk
}

// newReleaseServer — мок GitHub API с релизом tag и подписанным бинарником.
func newReleaseServer(t *testing.T, tag string, bin []byte, sk minisign.PrivateKey) *httptest.Server {
	t.Helper()
	name := fmt.Sprintf("workplace-%s-%s", runtime.GOOS, runtime.GOARCH)
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	sig, err := sk.Sign(bin, minisign.SignOptions{TrustedComment: "integration test"})
	require.NoError(t, err)
	sigBytes := sig.Encode()

	mux := http.NewServeMux()
	mux.HandleFunc(updaterLatestPath, func(w http.ResponseWriter, r *http.Request) {
		rel := updater.ReleaseInfo{TagName: tag, Assets: []updater.Asset{
			{Name: name, URL: "http://" + r.Host + "/download/" + name, Size: int64(len(bin))},
			{Name: name + ".minisig", URL: "http://" + r.Host + "/download/" + name + ".minisig", Size: int64(len(sigBytes))},
		}}
		_ = json.NewEncoder(w).Encode(rel)
	})
	mux.HandleFunc("/download/", func(w http.ResponseWriter, r *http.Request) {
		switch strings.TrimPrefix(r.URL.Path, "/download/") {
		case name:
			_, _ = w.Write(bin)
		case name + ".minisig":
			_, _ = w.Write(sigBytes)
		default:
			http.NotFound(w, r)
		}
	})
	s := httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s
}

// runUpdaterBin запускает бинарник и возвращает объединённый вывод.
func runUpdaterBin(t *testing.T, bin, dir string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func updaterReadFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return data
}

// applyRelease применяет релиз с мок-сервера к копии v1 и возвращает путь.
func applyRelease(t *testing.T, v1Path, apiURL, pub string) string {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "workplace")
	require.NoError(t, os.WriteFile(bin, updaterReadFile(t, v1Path), 0o755))
	u := updater.New(updater.Options{
		APIBaseURL:     apiURL,
		PublicKey:      pub,
		TargetPath:     bin,
		CurrentVersion: "v1.0.0",
	})
	rel, err := u.CheckForUpdate("v1.0.0")
	require.NoError(t, err)
	require.NotNil(t, rel)
	require.NoError(t, u.ApplyUpdate(rel))
	return bin
}

func TestUpdaterApplyAndRollback(t *testing.T) {
	requireTool(t, "go")
	root := updaterRepoRoot(t)
	buildDir := t.TempDir()
	pub, sk := updaterTestKey(t)

	v1 := buildUpdaterHelper(t, root, buildDir, "v1.0.0", "ok")
	v2ok := buildUpdaterHelper(t, root, buildDir, "v1.1.0", "ok")
	v2panic := buildUpdaterHelper(t, root, buildDir, "v1.1.0", "panic")
	v2config := buildUpdaterHelper(t, root, buildDir, "v1.1.0", "config")

	t.Run("успешное обновление", func(t *testing.T) {
		srv := newReleaseServer(t, "v1.1.0", updaterReadFile(t, v2ok), sk)
		bin := applyRelease(t, v1, srv.URL, pub)

		// Бинарник заменён, старый сохранён как .old, маркер записан.
		assert.Equal(t, updaterReadFile(t, v2ok), updaterReadFile(t, bin))
		assert.Equal(t, updaterReadFile(t, v1), updaterReadFile(t, bin+".old"))
		assert.FileExists(t, bin+".update-pending")

		// Первый запуск новой версии подтверждает инициализацию.
		out, err := runUpdaterBin(t, bin, filepath.Dir(bin))
		require.NoError(t, err, out)
		assert.Contains(t, out, "STARTED v1.1.0")
		assert.NoFileExists(t, bin+".old")
		assert.NoFileExists(t, bin+".update-pending")
	})

	t.Run("panic новой версии — откат .old", func(t *testing.T) {
		srv := newReleaseServer(t, "v1.1.0", updaterReadFile(t, v2panic), sk)
		bin := applyRelease(t, v1, srv.URL, pub)

		// Первый запуск: CheckStartup фиксирует попытку, затем panic.
		out, err := runUpdaterBin(t, bin, filepath.Dir(bin))
		require.Error(t, err, "новая версия должна упасть")
		assert.Contains(t, out, "симуляция сбоя новой версии")
		assert.FileExists(t, bin+".old")
		var m struct {
			Attempts int `json:"attempts"`
		}
		require.NoError(t, json.Unmarshal(updaterReadFile(t, bin+".update-pending"), &m))
		assert.Equal(t, 1, m.Attempts)

		// Следующий запуск: .old восстановлен, старая версия перезапущена.
		out, err = runUpdaterBin(t, bin, filepath.Dir(bin))
		require.NoError(t, err, out)
		assert.Contains(t, out, "ROLLED_BACK 1.0.0")
		assert.Contains(t, out, "STARTED v1.0.0")
		assert.Equal(t, updaterReadFile(t, v1), updaterReadFile(t, bin))
		assert.NoFileExists(t, bin+".old")
		assert.NoFileExists(t, bin+".update-pending")
	})

	t.Run("ошибка конфигурации — откат .old", func(t *testing.T) {
		srv := newReleaseServer(t, "v1.1.0", updaterReadFile(t, v2config), sk)
		bin := applyRelease(t, v1, srv.URL, pub)

		// Первый запуск: app.conf отсутствует — инициализация не завершена.
		out, err := runUpdaterBin(t, bin, filepath.Dir(bin))
		require.Error(t, err, "чтение конфигурации должно упасть")
		assert.Contains(t, out, "config:")
		assert.FileExists(t, bin+".old")

		// Следующий запуск откатывает .old.
		out, err = runUpdaterBin(t, bin, filepath.Dir(bin))
		require.NoError(t, err, out)
		assert.Contains(t, out, "ROLLED_BACK 1.0.0")
		assert.Contains(t, out, "STARTED v1.0.0")
		assert.Equal(t, updaterReadFile(t, v1), updaterReadFile(t, bin))
		assert.NoFileExists(t, bin+".update-pending")
	})
}
