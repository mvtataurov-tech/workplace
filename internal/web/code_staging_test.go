// REST API staging-зоны кода и панели Review: генерация → staging →
// правка → коммит, SSE-событие code_ready, команда чата «/generate
// <story_id>» и защита от path traversal. Все зависимости — in-memory
// фейки, удовлетворяющие интерфейсам app структурно.
package web

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/app"
	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// --- Фейки -------------------------------------------------------------------

// codeFakeStore — хранилище артефактов: одна история story_001.
type codeFakeStore struct{}

func (codeFakeStore) Load(id string) (*domain.Artifact, error) {
	if id != "story_001" {
		return nil, errNotFound
	}
	return &domain.Artifact{ID: id, Title: "Вход по логину", Type: domain.ArtifactStory, Content: "# История"}, nil
}

func (codeFakeStore) ListByStage(domain.Stage) ([]*domain.Artifact, error) { return nil, nil }

// codeFakeLLM — LLM-клиент генератора: отдаёт заготовленный ответ.
type codeFakeLLM struct {
	response string
	err      error
}

func (f *codeFakeLLM) Chat(context.Context, []llm.Message, llm.ChatOptions) (*llm.Response, error) {
	if f.err != nil {
		return nil, f.err
	}
	return &llm.Response{Content: f.response}, nil
}

// codeFakeGit — git-коммитер: журнал коммитов.
type codeFakeGit struct {
	mu      sync.Mutex
	commits []string
	files   [][]string
}

func (f *codeFakeGit) Commit(message string, files []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.commits = append(f.commits, message)
	f.files = append(f.files, append([]string(nil), files...))
	return nil
}

const webCodeResponse = "```go\n// filename: main.go\npackage main\n\nfunc main() {}\n```\n"

// newCodeEnv — сервер с подключённым генератором кода.
func newCodeEnv(t *testing.T) (*httptest.Server, *codeFakeGit, string) {
	t.Helper()
	out := t.TempDir()
	git := &codeFakeGit{}
	gen := app.NewCodeGenerator(&codeFakeLLM{response: webCodeResponse}, codeFakeStore{}, git,
		app.ProjectConfig{SkipValidation: true})
	gen.SetOutputDir(out)
	ts := newAPITestServer(t, Options{CodeGen: gen})
	t.Cleanup(ts.Close)
	return ts, git, out
}

// --- Полный поток ---------------------------------------------------------------

func TestCodeStagingAPI_FullFlow(t *testing.T) {
	ts, git, out := newCodeEnv(t)

	// Генерация: файлы в staging-зоне.
	resp, data := apiDo(t, ts, "POST", "/api/code/generate", map[string]any{"story_id": "story_001"}, apiToken())
	require.Equal(t, http.StatusOK, resp.StatusCode, string(data))
	var gen struct {
		Pending bool             `json:"pending"`
		StoryID string           `json:"story_id"`
		Files   []app.StagedFile `json:"files"`
	}
	require.NoError(t, json.Unmarshal(data, &gen))
	assert.True(t, gen.Pending)
	assert.Equal(t, "story_001", gen.StoryID)
	require.Len(t, gen.Files, 1)
	assert.Equal(t, "main.go", gen.Files[0].Path)
	assert.Contains(t, gen.Files[0].Content, "package main")
	assert.FileExists(t, filepath.Join(out, ".workplace", "staging", "main.go"))

	// Список pending-файлов.
	resp, data = apiDo(t, ts, "GET", "/api/code/staging", nil, apiToken())
	require.Equal(t, http.StatusOK, resp.StatusCode, string(data))
	assert.Contains(t, string(data), "package main")

	// Правка пользователя.
	resp, _ = apiDo(t, ts, "PUT", "/api/code/staging/main.go",
		map[string]any{"content": "package main // edited\n"}, apiToken())
	require.Equal(t, http.StatusOK, resp.StatusCode)

	// «Применить и закоммитить».
	resp, data = apiDo(t, ts, "POST", "/api/code/commit", map[string]any{}, apiToken())
	require.Equal(t, http.StatusOK, resp.StatusCode, string(data))
	var res struct {
		OK        bool     `json:"ok"`
		Committed []string `json:"committed"`
		Message   string   `json:"message"`
	}
	require.NoError(t, json.Unmarshal(data, &res))
	assert.True(t, res.OK)
	assert.Equal(t, []string{"main.go"}, res.Committed)
	assert.Equal(t, "feat(story_001): generated code", res.Message)

	git.mu.Lock()
	commits := append([]string(nil), git.commits...)
	gitFiles := append([][]string(nil), git.files...)
	git.mu.Unlock()
	require.Len(t, commits, 1)
	assert.Equal(t, "feat(story_001): generated code", commits[0])
	assert.Equal(t, []string{"main.go"}, gitFiles[0])

	// Правка доехала до проекта.
	saved, err := os.ReadFile(filepath.Join(out, "main.go"))
	require.NoError(t, err)
	assert.Equal(t, "package main // edited\n", string(saved))

	// Staging пуст; повторный коммит — 409.
	_, data = apiDo(t, ts, "GET", "/api/code/staging", nil, apiToken())
	var after struct {
		Pending bool `json:"pending"`
	}
	require.NoError(t, json.Unmarshal(data, &after))
	assert.False(t, after.Pending)

	resp, _ = apiDo(t, ts, "POST", "/api/code/commit", map[string]any{}, apiToken())
	assert.Equal(t, http.StatusConflict, resp.StatusCode)
}

func TestCodeStagingAPI_GenerateRequiresStory(t *testing.T) {
	ts, _, _ := newCodeEnv(t)
	resp, _ := apiDo(t, ts, "POST", "/api/code/generate", map[string]any{}, apiToken())
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)

	resp, _ = apiDo(t, ts, "POST", "/api/code/generate", map[string]any{"story_id": "нет"}, apiToken())
	assert.Equal(t, http.StatusInternalServerError, resp.StatusCode, "история не найдена — ошибка генерации")
}

func TestCodeStagingAPI_UpdateErrors(t *testing.T) {
	ts, _, out := newCodeEnv(t)
	_, _ = apiDo(t, ts, "POST", "/api/code/generate", map[string]any{"story_id": "story_001"}, apiToken())

	// Неизвестный файл — 404.
	resp, data := apiDo(t, ts, "PUT", "/api/code/staging/nope.go",
		map[string]any{"content": "x"}, apiToken())
	require.Equal(t, http.StatusNotFound, resp.StatusCode, string(data))

	// PUT с вложенным путём, которого нет в наборе, — 404 (не запись нового файла).
	resp, _ = apiDo(t, ts, "PUT", "/api/code/staging/pkg/a.go",
		map[string]any{"content": "x"}, apiToken())
	assert.Equal(t, http.StatusNotFound, resp.StatusCode)

	// Encoded-трыверсл через %2F: отклоняется хендлером (400) либо схлопывается
	// ServeMux'ом до статического 404 — главное, не 2xx и файл не записан.
	req, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/code/staging/..%2Fevil.go",
		strings.NewReader(`{"content":"x"}`))
	req.Header.Set("Content-Type", "application/json")
	resp2, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp2.Body.Close()
	assert.NotEqual(t, http.StatusOK, resp2.StatusCode)

	// GET на префиксе — 405.
	resp, _ = apiDo(t, ts, "GET", "/api/code/staging/main.go", nil, apiToken())
	assert.Equal(t, http.StatusMethodNotAllowed, resp.StatusCode)

	// Ничего не записано вне staging-зоны.
	assert.NoFileExists(t, filepath.Join(out, "evil.go"))
	assert.NoFileExists(t, filepath.Join(out, ".workplace", "evil.go"))
	assert.NoFileExists(t, filepath.Join(out, "pkg", "a.go"))
}

func TestCodeStagingAPI_Discard(t *testing.T) {
	ts, git, out := newCodeEnv(t)
	_, _ = apiDo(t, ts, "POST", "/api/code/generate", map[string]any{"story_id": "story_001"}, apiToken())

	resp, _ := apiDo(t, ts, "POST", "/api/code/discard", map[string]any{}, apiToken())
	require.Equal(t, http.StatusOK, resp.StatusCode)

	_, data := apiDo(t, ts, "GET", "/api/code/staging", nil, apiToken())
	assert.Contains(t, string(data), `"pending":false`)
	assert.NoDirExists(t, filepath.Join(out, ".workplace", "staging"))
	assert.Empty(t, git.commits)

	resp, _ = apiDo(t, ts, "POST", "/api/code/discard", map[string]any{}, apiToken())
	assert.Equal(t, http.StatusConflict, resp.StatusCode)
}

func TestCodeStagingAPI_NotConfigured(t *testing.T) {
	ts := newAPITestServer(t, Options{})
	defer ts.Close()

	for _, c := range []struct{ method, path string }{
		{"GET", "/api/code/staging"},
		{"POST", "/api/code/generate"},
		{"POST", "/api/code/commit"},
		{"POST", "/api/code/discard"},
	} {
		resp, _ := apiDo(t, ts, c.method, c.path, map[string]any{}, apiToken())
		assert.Equal(t, http.StatusNotImplemented, resp.StatusCode, c.method+" "+c.path)
	}
	resp, _ := apiDo(t, ts, "PUT", "/api/code/staging/main.go", map[string]any{"content": "x"}, apiToken())
	assert.Equal(t, http.StatusNotImplemented, resp.StatusCode)
}

// --- Команда чата и SSE ----------------------------------------------------------

func TestCodeGenerateCommandParsing(t *testing.T) {
	for _, c := range []struct {
		text string
		want string
		ok   bool
	}{
		{"/generate story_001", "story_001", true},
		{"/GENERATE  story_x ", "story_x", true},
		{"/generate", "", false},
		{"/generate    ", "", false},
		{"/cache-stats", "", false},
		{"сгенери /generate x", "", false},
	} {
		got, ok := codeGenerateCommand(c.text)
		assert.Equal(t, c.ok, ok, c.text)
		assert.Equal(t, c.want, got, c.text)
	}
}

func TestCodeGenerateChatCommand(t *testing.T) {
	ts, _, out := newCodeEnv(t)

	resp, data := apiDo(t, ts, "POST", "/api/chat", map[string]any{"message": "/generate story_001"}, apiToken())
	require.Equal(t, http.StatusOK, resp.StatusCode, string(data))
	assert.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"))

	evs := readSSE(t, strings.NewReader(string(data)))
	ns := names(evs)
	require.NotEmpty(t, ns)
	assert.Equal(t, "start", ns[0])
	assert.Equal(t, "done", ns[len(ns)-1])

	// Предложение открыть панель Review — в потоке ответа.
	var found bool
	for _, ev := range evs {
		if ev.Name == "token" {
			if t, _ := ev.Data["t"].(string); strings.Contains(t, "Review") {
				found = true
			}
		}
	}
	assert.True(t, found, "в потоке нет предложения открыть панель Review")

	// Файлы в staging-зоне; история чата не засорена командой.
	assert.FileExists(t, filepath.Join(out, ".workplace", "staging", "main.go"))
	_, state := apiDo(t, ts, "GET", "/api/state", nil, apiToken())
	assert.NotContains(t, state, "/generate")
}

func TestCodeReadyEventStream(t *testing.T) {
	ts, _, _ := newCodeEnv(t)

	// Подписчик на /api/events.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", ts.URL+"/api/events", nil)
	req.Header.Set("X-Session-Token", apiTestToken)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	go func() {
		time.Sleep(150 * time.Millisecond)
		_, _ = apiDo(t, ts, "POST", "/api/code/generate", map[string]any{"story_id": "story_001"}, apiToken())
	}()

	sc := bufio.NewScanner(resp.Body)
	found := false
	for sc.Scan() {
		if strings.Contains(sc.Text(), "code_ready") {
			found = true
			break
		}
	}
	assert.True(t, found, "событие code_ready не получено")
}
