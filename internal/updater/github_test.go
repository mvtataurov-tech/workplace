package updater

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeAsset — файл релиза на мок-сервере GitHub.
type fakeAsset struct {
	name string
	data []byte
}

// newGitHubServer поднимает мок GitHub API: метаданные релиза tag и ассеты.
func newGitHubServer(t *testing.T, tag string, assets []fakeAsset) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc(latestReleasePath, func(w http.ResponseWriter, r *http.Request) {
		rel := ReleaseInfo{TagName: tag, Name: "Релиз " + tag}
		for _, a := range assets {
			rel.Assets = append(rel.Assets, Asset{
				Name: a.name,
				URL:  "http://" + r.Host + "/download/" + a.name,
				Size: int64(len(a.data)),
			})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(rel)
	})
	mux.HandleFunc("/download/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/download/")
		for _, a := range assets {
			if a.name == name {
				_, _ = w.Write(a.data)
				return
			}
		}
		http.NotFound(w, r)
	})
	s := httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s
}

// platformAssetName — имя ассета бинарника для текущей ОС/архитектуры.
func platformAssetName(base string) string {
	name := fmt.Sprintf("%s-%s-%s", base, runtime.GOOS, runtime.GOARCH)
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return name
}

func TestCheckForUpdateNewer(t *testing.T) {
	srv := newGitHubServer(t, "v1.2.3", nil)
	u := New(Options{APIBaseURL: srv.URL})
	rel, err := u.CheckForUpdate("v1.2.2")
	require.NoError(t, err)
	require.NotNil(t, rel)
	assert.Equal(t, "v1.2.3", rel.TagName)
	assert.Equal(t, "1.2.3", rel.Version())
}

func TestCheckForUpdateNoUpdate(t *testing.T) {
	srv := newGitHubServer(t, "v1.2.3", nil)
	u := New(Options{APIBaseURL: srv.URL})
	for _, current := range []string{"v1.2.3", "1.2.3", "v1.10.0"} {
		rel, err := u.CheckForUpdate(current)
		require.NoError(t, err, current)
		assert.Nil(t, rel, "релиз не новее %s", current)
	}
}

func TestCheckForUpdateDevVersion(t *testing.T) {
	srv := newGitHubServer(t, "v0.0.1", nil)
	u := New(Options{APIBaseURL: srv.URL})
	rel, err := u.CheckForUpdate("dev")
	require.NoError(t, err)
	assert.NotNil(t, rel, "dev-сборка всегда получает предложение обновиться")
}

func TestCheckForUpdateAPIErrors(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"релизы не найдены", http.StatusNotFound, `{}`, "релизы не найдены"},
		{"сбой API", http.StatusInternalServerError, `{}`, "GitHub API вернул 500"},
		{"битый JSON", http.StatusOK, `{"tag_name":`, "разбор ответа"},
		{"релиз без тега", http.StatusOK, `{}`, "без tag_name"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(c.status)
				_, _ = w.Write([]byte(c.body))
			}))
			t.Cleanup(srv.Close)
			u := New(Options{APIBaseURL: srv.URL})
			_, err := u.CheckForUpdate("v1.0.0")
			require.Error(t, err)
			assert.Contains(t, err.Error(), c.want)
		})
	}
}

func TestCheckForUpdateRequestHeaders(t *testing.T) {
	var accept, agent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		accept = r.Header.Get("Accept")
		agent = r.Header.Get("User-Agent")
		_, _ = w.Write([]byte(`{"tag_name":"v9.9.9"}`))
	}))
	t.Cleanup(srv.Close)
	u := New(Options{APIBaseURL: srv.URL, CurrentVersion: "v1.0.0"})
	_, err := u.CheckForUpdate("v1.0.0")
	require.NoError(t, err)
	assert.Equal(t, "application/vnd.github+json", accept)
	assert.Contains(t, agent, "workplace-updater/v1.0.0")
}
