//go:build integration

// Package integration содержит интеграционные тесты Workplace: модули
// работают друг с другом без моков. Подменён только внешний LLM HTTP API
// (httptest-сервер, совместимый с OpenAI); git, файловое хранилище и
// shell-раннер — настоящие.
//
// Запуск: make test-integration
package integration

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/app"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/git"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/shell"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/storage"
)

// TestMain изолирует git от глобальной и системной конфигурации машины,
// чтобы результат не зависел от настроек разработчика.
func TestMain(m *testing.M) {
	tmp, err := os.MkdirTemp("", "workplace-it-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	cfg := filepath.Join(tmp, "gitconfig")
	_ = os.WriteFile(cfg, []byte("[init]\n\tdefaultBranch = main\n[commit]\n\tgpgsign = false\n"), 0o644)
	_ = os.Setenv("GIT_CONFIG_GLOBAL", cfg)
	_ = os.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	_ = os.Setenv("GIT_TERMINAL_PROMPT", "0")
	code := m.Run()
	_ = os.RemoveAll(tmp)
	os.Exit(code)
}

// requireTool пропускает тест, если внешняя утилита недоступна.
func requireTool(t *testing.T, name string) {
	t.Helper()
	if _, err := exec.LookPath(name); err != nil {
		t.Skipf("%s не найден в PATH", name)
	}
}

// --- Проект: настоящий git-репозиторий + файловое хранилище ------------------

type project struct {
	Dir    string
	Git    *git.GitManager
	Store  *storage.FileStore
	Stages *app.StageManager
}

// newProject создаёт git-репозиторий во временном каталоге с начальным
// коммитом, хранилище артефактов в .workplace и StageManager.
func newProject(t *testing.T) *project {
	t.Helper()
	requireTool(t, "git")
	dir := t.TempDir()
	g := git.NewGitManager(dir)
	require.NoError(t, g.Init())
	require.NoError(t, os.WriteFile(filepath.Join(dir, "README.md"), []byte("# demo\n"), 0o644))
	require.NoError(t, g.Commit("chore: init", []string{"README.md"}))

	store := storage.NewFileStore(filepath.Join(dir, storage.DefaultDir))
	return &project{Dir: dir, Git: g, Store: store, Stages: app.NewStageManager(store, g)}
}

// gitOut выполняет git в каталоге проекта и возвращает stdout.
func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %s: %s", strings.Join(args, " "), out)
	return strings.TrimSpace(string(out))
}

// commitSubjects — темы коммитов от старого к новому.
func commitSubjects(t *testing.T, dir string) []string {
	t.Helper()
	out := gitOut(t, dir, "log", "--reverse", "--format=%s")
	if out == "" {
		return nil
	}
	return strings.Split(out, "\n")
}

// trackedFiles — файлы под версионным контролем в HEAD.
func trackedFiles(t *testing.T, dir string) []string {
	t.Helper()
	out := gitOut(t, dir, "ls-files")
	if out == "" {
		return nil
	}
	return strings.Split(out, "\n")
}

// branches — имена локальных веток.
func branches(t *testing.T, dir string) []string {
	t.Helper()
	return strings.Fields(gitOut(t, dir, "branch", "--format=%(refname:short)"))
}

// --- Фейковый OpenAI-совместимый сервер ---------------------------------------

// chatRequest — разобранное тело запроса /chat/completions.
type chatRequest struct {
	Model    string `json:"model"`
	Stream   bool   `json:"stream"`
	Messages []struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	} `json:"messages"`
}

// text — склеенное содержимое всех сообщений запроса.
func (r chatRequest) text() string {
	var b strings.Builder
	for _, m := range r.Messages {
		b.WriteString(m.Content)
		b.WriteString("\n")
	}
	return b.String()
}

// reply — сценарий ответа фейкового сервера на очередной запрос.
type reply struct {
	Status    int           // HTTP-статус (0 — 200)
	Content   string        // текст ответа
	Reasoning string        // поле reasoning_content (рассуждения)
	Header    http.Header   // дополнительные заголовки
	Delay     time.Duration // задержка перед ответом
}

// llmServer записывает запросы и отвечает по сценарию respond.
type llmServer struct {
	*httptest.Server
	mu       sync.Mutex
	requests []chatRequest
}

// newLLMServer поднимает сервер; номер запроса (с нуля) передаётся в respond.
func newLLMServer(t *testing.T, respond func(n int, req chatRequest) reply) *llmServer {
	t.Helper()
	s := &llmServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		var req chatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		n := len(s.requests)
		s.requests = append(s.requests, req)
		s.mu.Unlock()

		rep := respond(n, req)
		if rep.Delay > 0 {
			select {
			case <-time.After(rep.Delay):
			case <-r.Context().Done():
				return
			}
		}
		for k, v := range rep.Header {
			w.Header()[k] = v
		}
		if rep.Status >= 400 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(rep.Status)
			_, _ = fmt.Fprintf(w, `{"error":{"message":"scripted failure %d","type":"server_error"}}`, rep.Status)
			return
		}
		if req.Stream {
			writeSSE(w, req.Model, rep)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		msg := map[string]any{"role": "assistant", "content": rep.Content}
		if rep.Reasoning != "" {
			msg["reasoning_content"] = rep.Reasoning
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-it", "object": "chat.completion", "model": req.Model,
			"choices": []any{map[string]any{"index": 0, "message": msg, "finish_reason": "stop"}},
			"usage":   map[string]int{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15},
		})
	}))
	t.Cleanup(s.Close)
	return s
}

// writeSSE отдаёт ответ потоком server-sent events по кускам из 8 рун.
func writeSSE(w http.ResponseWriter, model string, rep reply) {
	w.Header().Set("Content-Type", "text/event-stream")
	flusher, _ := w.(http.Flusher)
	send := func(delta map[string]any, finish any) {
		b, _ := json.Marshal(map[string]any{
			"id": "chatcmpl-it", "object": "chat.completion.chunk", "model": model,
			"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}},
		})
		_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
		if flusher != nil {
			flusher.Flush()
		}
	}
	if rep.Reasoning != "" {
		send(map[string]any{"reasoning_content": rep.Reasoning}, nil)
	}
	runes := []rune(rep.Content)
	for i := 0; i < len(runes); i += 8 {
		end := i + 8
		if end > len(runes) {
			end = len(runes)
		}
		send(map[string]any{"content": string(runes[i:end])}, nil)
	}
	send(map[string]any{}, "stop")
	_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	if flusher != nil {
		flusher.Flush()
	}
}

// Calls — число полученных запросов.
func (s *llmServer) Calls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.requests)
}

// Requests — копия записанных запросов.
func (s *llmServer) Requests() []chatRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]chatRequest(nil), s.requests...)
}

// always — сценарий «всегда один ответ».
func always(rep reply) func(int, chatRequest) reply {
	return func(int, chatRequest) reply { return rep }
}

// fastRetry — повторы без заметных пауз.
func fastRetry(attempts int) *llm.RetryConfig {
	return &llm.RetryConfig{
		MaxAttempts:  attempts,
		InitialDelay: llm.Duration(time.Millisecond),
		MaxDelay:     llm.Duration(2 * time.Millisecond),
	}
}

// newClient создаёт настоящий LLM-клиент, направленный на фейковый сервер.
func newClient(t *testing.T, s *llmServer, mutate func(*llm.Config), cache ...*llm.Cache) *llm.LLMClient {
	t.Helper()
	cfg := llm.Config{
		Endpoint: s.URL + "/v1",
		APIKey:   "test-key",
		Model:    "primary-model",
		Retry:    fastRetry(3),
	}
	if mutate != nil {
		mutate(&cfg)
	}
	return llm.NewLLMClient(cfg, cache...)
}

// --- Shell и fake gh ---------------------------------------------------------

func newShell() shell.ShellRunner { return shell.NewShellRunner(shell.WithTimeout(2 * time.Minute)) }

// installFakeGH кладёт в начало PATH скрипт gh, отвечающий на
// «gh pr view <branch> --json state -q .state» значением из файла
// <dir>/<ветка с / → _>. Возвращает функцию установки состояния PR ветки.
// Тест, вызывающий её, не может быть параллельным (меняется PATH).
func installFakeGH(t *testing.T) (setState func(branch, state string)) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake gh рассчитан на POSIX shell")
	}
	bin, states := t.TempDir(), t.TempDir()
	script := `#!/bin/sh
branch="$3"
f="$GH_STATE_DIR/$(printf %s "$branch" | tr / _)"
if [ -f "$f" ]; then cat "$f"; exit 0; fi
echo "no pull requests found for branch \"$branch\"" >&2
exit 1
`
	require.NoError(t, os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GH_STATE_DIR", states)
	return func(branch, state string) {
		name := strings.ReplaceAll(branch, "/", "_")
		require.NoError(t, os.WriteFile(filepath.Join(states, name), []byte(state+"\n"), 0o644))
	}
}
