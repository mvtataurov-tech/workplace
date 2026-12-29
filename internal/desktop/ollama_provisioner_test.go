// ollama_provisioner_test.go — тесты провижинера без сети и без настоящего
// ollama: GitHub API и скачивание имитирует httptest-сервер, архивы релиза
// собираются в памяти. E2E-цикл с реальным бинарником не поднимается: менеджер
// покрыт ollama_manager_test.go, здесь — только логика провижинера.
package desktop

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// buildArchive — архив релиза в памяти: zip или tgz из пары имя→содержимое.
func buildArchive(t *testing.T, kind archiveKind, files map[string]string) string {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "archive-*")
	require.NoError(t, err)
	defer f.Close()

	switch kind {
	case kindZip:
		zw := zip.NewWriter(f)
		for name, content := range files {
			w, werr := zw.Create(name)
			require.NoError(t, werr)
			_, werr = w.Write([]byte(content))
			require.NoError(t, werr)
		}
		require.NoError(t, zw.Close())
	case kindTgz:
		gw := gzip.NewWriter(f)
		tw := tar.NewWriter(gw)
		for name, content := range files {
			require.NoError(t, tw.WriteHeader(&tar.Header{
				Name: name, Mode: 0o644, Size: int64(len(content)),
			}))
			_, werr := tw.Write([]byte(content))
			require.NoError(t, werr)
		}
		require.NoError(t, tw.Close())
		require.NoError(t, gw.Close())
	}
	return f.Name()
}

// progressEvent — одно событие OnProgress для ассертов.
type progressEvent struct {
	pct float64
	msg string
}

// progressCollector собирает события прогресса (вызывается из одного потока).
type progressCollector struct {
	events []progressEvent
}

func (c *progressCollector) fn() ProgressFunc {
	return func(pct float64, msg string) {
		c.events = append(c.events, progressEvent{pct, msg})
	}
}

func (c *progressCollector) pcts() []float64 {
	out := make([]float64, 0, len(c.events))
	for _, e := range c.events {
		out = append(out, e.pct)
	}
	return out
}

func (c *progressCollector) lastMsg() string {
	if len(c.events) == 0 {
		return ""
	}
	return c.events[len(c.events)-1].msg
}

// TestFallbackAssetName — conventional имена ассетов по платформам.
func TestFallbackAssetName(t *testing.T) {
	name, kind := fallbackAssetName("linux", "amd64")
	assert.Equal(t, "ollama-linux-amd64.tgz", name)
	assert.Equal(t, kindTgz, kind)

	name, kind = fallbackAssetName("windows", "arm64")
	assert.Equal(t, "ollama-windows-arm64.zip", name)
	assert.Equal(t, kindZip, kind)

	// darwin — universal-сборка независимо от архитектуры.
	name, kind = fallbackAssetName("darwin", "arm64")
	assert.Equal(t, "ollama-darwin.zip", name)
	assert.Equal(t, kindZip, kind)
}

// TestAssetMatchesPlatform — платформенные правила второго эшелона: точное
// совпадение, отсев rocm и чужой архитектуры.
func TestAssetMatchesPlatform(t *testing.T) {
	assert.True(t, assetMatchesPlatform("ollama-linux-amd64.tgz", "linux", "amd64"))
	assert.False(t, assetMatchesPlatform("ollama-linux-amd64-rocm.tgz", "linux", "amd64"),
		"rocm-вариант не должен выбираться")
	assert.False(t, assetMatchesPlatform("ollama-linux-arm64.tgz", "linux", "amd64"))
	assert.True(t, assetMatchesPlatform("ollama-windows-0.5.7.zip", "windows", "amd64"),
		"имя с версией внутри допустимо")
	assert.True(t, assetMatchesPlatform("ollama-darwin.zip", "darwin", "arm64"))
}

// TestInstallTarget — маршрутизация записей архива в .workplace: бинарник и
// lib/ ставятся, прочий мусор (README, share/) отбрасывается.
func TestInstallTarget(t *testing.T) {
	cases := []struct {
		entry string
		rel   string
		isBin bool
		ok    bool
	}{
		{"ollama", "bin/ollama", true, true},
		{"ollama.exe", "bin/ollama.exe", true, true},
		{"./ollama", "bin/ollama", true, true},
		{"bin/ollama", "bin/ollama", true, true},
		{"lib/ollama/cuda_v12/ggml.so", "lib/ollama/cuda_v12/ggml.so", false, true},
		{"README.md", "", false, false},
		{"share/doc/ollama/x", "", false, false},
	}
	for _, tc := range cases {
		rel, isBin, ok := installTarget(tc.entry)
		assert.Equal(t, tc.rel, rel, "entry %q", tc.entry)
		assert.Equal(t, tc.isBin, isBin, "entry %q", tc.entry)
		assert.Equal(t, tc.ok, ok, "entry %q", tc.entry)
	}
}

// TestExtractArchive — round-trip распаковки zip и tgz: бинарник на месте с
// битом исполнения (Unix), lib-запись сохранена, мусор отброшен.
func TestExtractArchive(t *testing.T) {
	script := "#!/bin/sh\necho fake\n"
	cases := []struct {
		name   string
		kind   archiveKind
		files  map[string]string
		libRel string
	}{
		{
			name: kindZipName, kind: kindZip,
			files:  map[string]string{"ollama": script, "lib/ollama/keep.txt": "x", "README.md": "skip"},
			libRel: "lib/ollama/keep.txt",
		},
		{
			name: kindTgzName, kind: kindTgz,
			files:  map[string]string{"bin/ollama": script, "lib/ollama/cuda_v12/ggml.so": "x", "README.md": "skip"},
			libRel: "lib/ollama/cuda_v12/ggml.so",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			src := buildArchive(t, tc.kind, tc.files)

			require.NoError(t, extractArchive(src, root, tc.kind))

			binPath := filepath.Join(root, "bin", ollamaExeName())
			data, err := os.ReadFile(binPath)
			require.NoError(t, err, "бинарник не распакован")
			assert.Equal(t, script, string(data))

			_, err = os.Stat(filepath.Join(root, filepath.FromSlash(tc.libRel)))
			assert.NoError(t, err, "lib-запись не распакована")

			_, err = os.Stat(filepath.Join(root, "README.md"))
			assert.True(t, os.IsNotExist(err), "мусор из архива попал в .workplace")

			if runtime.GOOS != "windows" {
				fi, err := os.Stat(binPath)
				require.NoError(t, err)
				assert.Equal(t, os.FileMode(0o755), fi.Mode().Perm(), "бит исполнения потерян")
			}
		})
	}
}

const (
	kindZipName = "zip"
	kindTgzName = "tgz"
)

// TestModelMatches — совпадение имён с учётом суффикса :latest.
func TestModelMatches(t *testing.T) {
	assert.True(t, modelMatches("qwen2.5-coder:1.5b", "qwen2.5-coder:1.5b"))
	assert.True(t, modelMatches("qwen2.5-coder:1.5b-latest", "qwen2.5-coder:1.5b"),
		":latest эквивалентен отсутствию тега")
	assert.False(t, modelMatches("llama3:8b", "qwen2.5-coder:1.5b"))
}

// TestProvisionerEnsureModelPulls — модели нет в /api/tags: провижинер тянет
// её через /api/pull и репортит прогресс из NDJSON-стрима.
func TestProvisionerEnsureModelPulls(t *testing.T) {
	var pulledModel string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"models":[{"name":"llama3:8b"}]}`)
		case "/api/pull":
			var body struct {
				Model string `json:"model"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			pulledModel = body.Model
			w.Header().Set("Content-Type", "application/x-ndjson")
			for _, line := range []string{
				`{"status":"pulling manifest"}`,
				`{"status":"pulling abc123","total":200,"completed":50}`,
				`{"status":"pulling abc123","total":200,"completed":150}`,
				`{"status":"verifying sha256:abc"}`,
				`{"status":"success"}`,
			} {
				_, _ = fmt.Fprintln(w, line)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	prog := &progressCollector{}
	prov := NewOllamaProvisioner(ProvisionOptions{
		Host:       strings.TrimPrefix(srv.URL, "http://"),
		Model:      DefaultOllamaModel,
		OnProgress: prog.fn(),
	})

	require.NoError(t, prov.EnsureModel(context.Background()))
	assert.Equal(t, DefaultOllamaModel, pulledModel, "модель не передана в /api/pull")

	// 50/200 и 150/200 → ровно 25% и 75%; финал — 100% с сообщением о загрузке.
	assert.Contains(t, prog.pcts(), 25.0)
	assert.Contains(t, prog.pcts(), 75.0)
	assert.Equal(t, float64(100), prog.events[len(prog.events)-1].pct)
	assert.Contains(t, prog.lastMsg(), "загружена")
}

// TestProvisionerEnsureModelSkipsWhenPresent — модель уже есть: pull не вызывается.
func TestProvisionerEnsureModelSkipsWhenPresent(t *testing.T) {
	var pulled bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"models":[{"name":%q}]}`, DefaultOllamaModel)
		case "/api/pull":
			pulled = true
			w.WriteHeader(http.StatusInternalServerError) // если дошли — тест падает
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	prov := NewOllamaProvisioner(ProvisionOptions{
		Host:  strings.TrimPrefix(srv.URL, "http://"),
		Model: DefaultOllamaModel,
	})

	require.NoError(t, prov.EnsureModel(context.Background()))
	assert.False(t, pulled, "/api/pull не должен вызываться при наличии модели")
}

// TestProvisionerEnsureBinaryDownloads — установка с нуля: резолв релиза через
// API, первая попытка скачивания падает (проверка retry), вторая успешна,
// бинарник распакован и проверен запуском --version.
func TestProvisionerEnsureBinaryDownloads(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("проверка --version требует исполняемый файл; на Windows — smoke через менеджер")
	}

	script := "#!/bin/sh\necho \"ollama version 0.0.0-test\"\n"
	wantName, kind := fallbackAssetName(runtime.GOOS, runtime.GOARCH)

	entry := "ollama"
	if kind == kindTgz {
		entry = "bin/ollama"
	}
	archivePath := buildArchive(t, kind, map[string]string{entry: script})

	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifest":
			// URL ассета строим из r.Host — без общего изменяемого состояния.
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w,
				`{"tag_name":"v0.0.0-test","assets":[{"name":%q,"browser_download_url":"http://%s/dl"}]}`,
				wantName, r.Host)
		case "/dl":
			if attempts.Add(1) == 1 {
				w.WriteHeader(http.StatusInternalServerError) // первая попытка — сбой сети/сервера
				return
			}
			http.ServeFile(w, r, archivePath)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	prog := &progressCollector{}
	prov := NewOllamaProvisioner(ProvisionOptions{
		APIURL:     srv.URL + "/manifest",
		Retries:    3,
		OnProgress: prog.fn(),
		Logf:       func(string, ...any) {}, // тишина в выводе теста
	})

	workDir := t.TempDir()
	require.NoError(t, prov.EnsureBinary(context.Background(), workDir))

	binPath := filepath.Join(workDir, ".workplace", "bin", ollamaExeName())
	data, err := os.ReadFile(binPath)
	require.NoError(t, err, "бинарник не установлен")
	assert.Equal(t, script, string(data))

	// .part-файл убран, попытка повторилась.
	_, err = os.Stat(binPath + ".part")
	assert.True(t, os.IsNotExist(err), ".part не убран после распаковки")
	assert.Equal(t, int32(2), attempts.Load(), "первая неудача должна была повториться")
	assert.Contains(t, prog.lastMsg(), "установлена")

	// Повторный вызов — уже установлено, без сети.
	require.NoError(t, prov.EnsureBinary(context.Background(), workDir))
	assert.Equal(t, int32(2), attempts.Load(), "повторный EnsureBinary не должен качать")
}

// TestProvisionerEnsureBinarySkipsWhenPresent — бинарник уже лежит в
// .workplace/bin: установка пропускается без единого сетевого запроса.
func TestProvisionerEnsureBinarySkipsWhenPresent(t *testing.T) {
	workDir := t.TempDir()
	binPath := filepath.Join(workDir, ".workplace", "bin", ollamaExeName())
	require.NoError(t, os.MkdirAll(filepath.Dir(binPath), 0o755))
	require.NoError(t, os.WriteFile(binPath, []byte("#!/bin/sh\n"), 0o755))

	prog := &progressCollector{}
	prov := NewOllamaProvisioner(ProvisionOptions{
		// APIURL — заведомо мёртвый: если до сети дойдёт, тест упадёт по ошибке.
		APIURL:     "http://127.0.0.1:1/manifest",
		OnProgress: prog.fn(),
	})

	require.NoError(t, prov.EnsureBinary(context.Background(), workDir))
	assert.Equal(t, float64(100), prog.events[len(prog.events)-1].pct)
	assert.Contains(t, prog.lastMsg(), "уже установлена")
}
