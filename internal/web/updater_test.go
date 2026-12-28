// Тесты REST API автообновления: /api/v1/updater/check|apply.
// GitHub API подменяется httptest-сервером, подписи — фейковым ключом
// minisign; обновляемый бинарник — временный файл.
package web

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/jedisct1/go-minisign"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
	"github.com/mvtataurov-tech/workplace/internal/updater"
)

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

// updaterGitHubMock — мок GitHub API с релизом tag и подписанным бинарником.
func updaterGitHubMock(t *testing.T, tag string, bin []byte, sk minisign.PrivateKey) *httptest.Server {
	t.Helper()
	name := fmt.Sprintf("workplace-%s-%s", runtime.GOOS, runtime.GOARCH)
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	sig, err := sk.Sign(bin, minisign.SignOptions{TrustedComment: "test"})
	require.NoError(t, err)
	sigBytes := sig.Encode()

	mux := http.NewServeMux()
	mux.HandleFunc("/repos/mvtataurov-tech/workplace/releases/latest", func(w http.ResponseWriter, r *http.Request) {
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

// newUpdaterEnv — сервер с настроенным автообновлением на временный бинарник.
func newUpdaterEnv(t *testing.T, u *updater.Updater) (*env, string) {
	t.Helper()
	for _, k := range []string{llm.EnvEndpoint, llm.EnvAPIKey, llm.EnvModel, llm.EnvMaxTokens, llm.EnvStreamUsage} {
		t.Setenv(k, "")
	}
	dir := t.TempDir()
	target := filepath.Join(dir, "workplace")
	require.NoError(t, os.WriteFile(target, []byte("старый бинарник"), 0o755))
	f := &fakeLLM{}
	s, err := New(Options{
		ConfigPath:  filepath.Join(dir, "llm.json"),
		NewProvider: func(llm.Config) llm.LLMProvider { return f },
		Updater:     u,
	})
	require.NoError(t, err)
	ts := httptest.NewServer(s)
	t.Cleanup(ts.Close)
	return &env{srv: s, ts: ts, llm: f}, target
}

func TestUpdaterNotConfigured(t *testing.T) {
	e := newEnv(t, &fakeLLM{})
	r, body := e.do(t, "GET", "/api/v1/updater/check", "")
	assert.Equal(t, http.StatusNotImplemented, r.StatusCode, body)
	r, body = e.do(t, "POST", "/api/v1/updater/apply", "{}")
	assert.Equal(t, http.StatusNotImplemented, r.StatusCode, body)
}

func TestUpdaterCheckAvailable(t *testing.T) {
	pub, sk := updaterTestKey(t)
	srv := updaterGitHubMock(t, "v1.1.0", []byte("новый бинарник"), sk)
	u := updater.New(updater.Options{APIBaseURL: srv.URL, PublicKey: pub, CurrentVersion: "v1.0.0"})
	e, _ := newUpdaterEnv(t, u)

	r, body := e.do(t, "GET", "/api/v1/updater/check", "")
	require.Equal(t, http.StatusOK, r.StatusCode, body)
	var resp struct {
		UpdateAvailable bool                 `json:"update_available"`
		CurrentVersion  string               `json:"current_version"`
		Release         *updater.ReleaseInfo `json:"release"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &resp))
	assert.True(t, resp.UpdateAvailable)
	assert.Equal(t, "v1.0.0", resp.CurrentVersion)
	require.NotNil(t, resp.Release)
	assert.Equal(t, "v1.1.0", resp.Release.TagName)
}

func TestUpdaterCheckNoUpdate(t *testing.T) {
	pub, sk := updaterTestKey(t)
	srv := updaterGitHubMock(t, "v1.0.0", []byte("бинарник"), sk)
	u := updater.New(updater.Options{APIBaseURL: srv.URL, PublicKey: pub, CurrentVersion: "v1.0.0"})
	e, _ := newUpdaterEnv(t, u)

	r, body := e.do(t, "GET", "/api/v1/updater/check", "")
	require.Equal(t, http.StatusOK, r.StatusCode, body)
	assert.Contains(t, body, `"update_available":false`)
	assert.Contains(t, body, `"release":null`)
}

func TestUpdaterCheckUpstreamError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	u := updater.New(updater.Options{APIBaseURL: srv.URL, CurrentVersion: "v1.0.0"})
	e, _ := newUpdaterEnv(t, u)

	r, _ := e.do(t, "GET", "/api/v1/updater/check", "")
	assert.Equal(t, http.StatusBadGateway, r.StatusCode)
}

func TestUpdaterApplySuccess(t *testing.T) {
	pub, sk := updaterTestKey(t)
	newBin := []byte("новый бинарник v1.1.0")
	srv := updaterGitHubMock(t, "v1.1.0", newBin, sk)
	dir := t.TempDir()
	target := filepath.Join(dir, "workplace")
	require.NoError(t, os.WriteFile(target, []byte("старый бинарник"), 0o755))
	u := updater.New(updater.Options{APIBaseURL: srv.URL, PublicKey: pub, TargetPath: target, CurrentVersion: "v1.0.0"})
	e, _ := newUpdaterEnv(t, u)

	r, body := e.do(t, "POST", "/api/v1/updater/apply", "{}")
	require.Equal(t, http.StatusOK, r.StatusCode, body)
	assert.Contains(t, body, `"updated":true`)
	assert.Contains(t, body, `"restart_required":true`)
	assert.Contains(t, body, `"version":"1.1.0"`)

	got, err := os.ReadFile(target)
	require.NoError(t, err)
	assert.Equal(t, newBin, got)
	assert.FileExists(t, target+".old")
	assert.FileExists(t, target+".update-pending")

	// Повторный apply: релиз уже применён, обновлений нет.
	r, body = e.do(t, "POST", "/api/v1/updater/apply", "{}")
	require.Equal(t, http.StatusOK, r.StatusCode, body)
	assert.Contains(t, body, `"updated":false`)
}

func TestUpdaterApplyNoUpdate(t *testing.T) {
	pub, sk := updaterTestKey(t)
	srv := updaterGitHubMock(t, "v1.0.0", []byte("бинарник"), sk)
	u := updater.New(updater.Options{APIBaseURL: srv.URL, PublicKey: pub, CurrentVersion: "v1.0.0"})
	e, _ := newUpdaterEnv(t, u)

	r, body := e.do(t, "POST", "/api/v1/updater/apply", "{}")
	require.Equal(t, http.StatusOK, r.StatusCode, body)
	assert.Contains(t, body, `"updated":false`)
}

func TestUpdaterApplyBadSignature(t *testing.T) {
	pub, _ := updaterTestKey(t)
	_, otherSk := updaterTestKey(t)
	// Подпись чужим ключом: проверка подписи должна провалиться.
	srv := updaterGitHubMock(t, "v1.1.0", []byte("подменённый бинарник"), otherSk)
	dir := t.TempDir()
	target := filepath.Join(dir, "workplace")
	require.NoError(t, os.WriteFile(target, []byte("старый бинарник"), 0o755))
	u := updater.New(updater.Options{APIBaseURL: srv.URL, PublicKey: pub, TargetPath: target, CurrentVersion: "v1.0.0"})
	e, _ := newUpdaterEnv(t, u)

	r, body := e.do(t, "POST", "/api/v1/updater/apply", "{}")
	assert.Equal(t, http.StatusInternalServerError, r.StatusCode, body)
	assert.Contains(t, body, "подпись релиза недействительна")
	got, _ := os.ReadFile(target)
	assert.Equal(t, []byte("старый бинарник"), got)
}

func TestUpdaterMethodNotAllowed(t *testing.T) {
	pub, sk := updaterTestKey(t)
	srv := updaterGitHubMock(t, "v1.1.0", []byte("бинарник"), sk)
	u := updater.New(updater.Options{APIBaseURL: srv.URL, PublicKey: pub, CurrentVersion: "v1.0.0"})
	e, _ := newUpdaterEnv(t, u)

	r, _ := e.do(t, "POST", "/api/v1/updater/check", "{}")
	assert.Equal(t, http.StatusMethodNotAllowed, r.StatusCode)
	r, _ = e.do(t, "GET", "/api/v1/updater/apply", "")
	assert.Equal(t, http.StatusMethodNotAllowed, r.StatusCode)
}
