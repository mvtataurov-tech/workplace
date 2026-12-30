package web

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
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

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// fakeLLM — управляемый провайдер: отдаёт заданные чанки; если hold — после
// них молчит до отмены контекста и сообщает о ней.
type fakeLLM struct {
	chunks    []llm.StreamChunk
	hold      bool
	chatErr   error
	cancelled chan struct{}

	mu       sync.Mutex
	gotHist  []llm.Message
	gotOpts  llm.ChatOptions
	chatOpts llm.ChatOptions // параметры последнего Chat
}

func (f *fakeLLM) Chat(_ context.Context, _ []llm.Message, opts llm.ChatOptions) (*llm.Response, error) {
	f.mu.Lock()
	f.chatOpts = opts
	f.mu.Unlock()
	if f.chatErr != nil {
		return nil, f.chatErr
	}
	return &llm.Response{Content: "pong", Model: "fake-model"}, nil
}

func (f *fakeLLM) ChatWithTools(ctx context.Context, msgs []llm.Message, _ []llm.Tool, opts llm.ChatOptions) (*llm.Response, error) {
	return f.Chat(ctx, msgs, opts)
}

func (f *fakeLLM) Stream(ctx context.Context, msgs []llm.Message, opts llm.ChatOptions) (<-chan llm.StreamChunk, error) {
	f.mu.Lock()
	f.gotHist = append([]llm.Message(nil), msgs...)
	f.gotOpts = opts
	f.mu.Unlock()

	ch := make(chan llm.StreamChunk)
	go func() {
		defer close(ch)
		for _, c := range f.chunks {
			select {
			case ch <- c:
			case <-ctx.Done():
				if f.cancelled != nil {
					close(f.cancelled)
				}
				return
			}
		}
		if f.hold {
			<-ctx.Done()
			if f.cancelled != nil {
				close(f.cancelled)
			}
		}
	}()
	return ch, nil
}

type env struct {
	srv  *Server
	ts   *httptest.Server
	llm  *fakeLLM
	path string
}

func newEnv(t *testing.T, f *fakeLLM) *env {
	t.Helper()
	for _, k := range []string{llm.EnvEndpoint, llm.EnvAPIKey, llm.EnvModel, llm.EnvMaxTokens, llm.EnvStreamUsage} {
		t.Setenv(k, "")
	}
	t.Setenv(llm.EnvMasterPassword, "test-master") // ключ API сохраняется зашифрованным
	path := filepath.Join(t.TempDir(), "sub", "llm.json")
	s, err := New(Options{ConfigPath: path, NewProvider: func(llm.Config) llm.LLMProvider { return f }})
	require.NoError(t, err)
	ts := httptest.NewServer(s)
	t.Cleanup(ts.Close)
	return &env{srv: s, ts: ts, llm: f, path: path}
}

func (e *env) do(t *testing.T, method, path, body string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(method, e.ts.URL+path, strings.NewReader(body))
	require.NoError(t, err)
	if method != http.MethodGet {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp, string(data)
}

type sseEvent struct {
	Name string
	Data map[string]any
}

// readSSE читает события до конца потока.
func readSSE(t *testing.T, r io.Reader) []sseEvent {
	t.Helper()
	var out []sseEvent
	sc := bufio.NewScanner(r)
	var name string
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "event: "):
			name = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			var m map[string]any
			require.NoError(t, json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &m))
			out = append(out, sseEvent{name, m})
		}
	}
	return out
}

func names(evs []sseEvent) []string {
	var n []string
	for _, e := range evs {
		n = append(n, e.Name)
	}
	return n
}

func TestChatStreamsSSE(t *testing.T) {
	e := newEnv(t, &fakeLLM{chunks: []llm.StreamChunk{
		{Content: "При"}, {Content: "вет"}, {Done: true},
	}})

	resp, body := e.do(t, "POST", "/api/chat", `{"message":"hi"}`)
	require.Equal(t, 200, resp.StatusCode)
	assert.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"))

	evs := readSSE(t, strings.NewReader(body))
	assert.Equal(t, []string{"start", "token", "token", "done"}, names(evs))
	assert.Equal(t, "При", evs[1].Data["t"])
	assert.EqualValues(t, 2, evs[3].Data["tokens"])
	assert.Equal(t, false, evs[3].Data["exact"])

	// История сохранена: вопрос и ответ.
	_, state := e.do(t, "GET", "/api/state", "")
	var st struct {
		History []messageDTO `json:"history"`
		Busy    bool         `json:"busy"`
	}
	require.NoError(t, json.Unmarshal([]byte(state), &st))
	assert.Equal(t, []messageDTO{{"user", "hi"}, {"assistant", "Привет"}}, st.History)
	assert.False(t, st.Busy)
}

func TestChatUsageIsExact(t *testing.T) {
	e := newEnv(t, &fakeLLM{chunks: []llm.StreamChunk{
		{Content: "a"}, {Content: "b"}, {Usage: &llm.Usage{CompletionTokens: 9}}, {Done: true},
	}})
	_, body := e.do(t, "POST", "/api/chat", `{"message":"hi"}`)
	evs := readSSE(t, strings.NewReader(body))
	last := evs[len(evs)-1]
	assert.Equal(t, "done", last.Name)
	assert.EqualValues(t, 9, last.Data["tokens"])
	assert.Equal(t, true, last.Data["exact"])
	assert.Contains(t, names(evs), "usage")
}

func TestChatErrorEventKeepsPartial(t *testing.T) {
	e := newEnv(t, &fakeLLM{chunks: []llm.StreamChunk{
		{Content: "часть"}, {Done: true, Err: errors.New("connection reset")},
	}})
	_, body := e.do(t, "POST", "/api/chat", `{"message":"q"}`)
	evs := readSSE(t, strings.NewReader(body))
	last := evs[len(evs)-1]
	assert.Equal(t, "error", last.Name)
	assert.Equal(t, "connection reset", last.Data["message"])
	assert.EqualValues(t, 1, last.Data["tokens"])

	// Повтор: вопрос не дублируется, частичный ответ отброшен.
	e.llm.chunks = []llm.StreamChunk{{Content: "целый"}, {Done: true}}
	_, body = e.do(t, "POST", "/api/chat", `{"retry":true}`)
	assert.Equal(t, "done", names(readSSE(t, strings.NewReader(body)))[2])

	e.llm.mu.Lock()
	defer e.llm.mu.Unlock()
	assert.Equal(t, []llm.Message{{Role: "user", Content: "q"}}, e.llm.gotHist)
}

func TestChatCancelOnDisconnect(t *testing.T) {
	f := &fakeLLM{chunks: []llm.StreamChunk{{Content: "раз"}}, hold: true, cancelled: make(chan struct{})}
	e := newEnv(t, f)

	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "POST", e.ts.URL+"/api/chat", strings.NewReader(`{"message":"hi"}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	// Дожидаемся первого токена и «нажимаем Стоп».
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		if strings.HasPrefix(sc.Text(), "event: token") {
			break
		}
	}
	cancel()

	select {
	case <-f.cancelled:
	case <-time.After(3 * time.Second):
		t.Fatal("контекст запроса к LLM не отменён после отключения клиента")
	}

	// Сервер освободился, полученная часть сохранена.
	require.Eventually(t, func() bool {
		_, state := e.do(t, "GET", "/api/state", "")
		return strings.Contains(state, `"busy":false`) && strings.Contains(state, "раз")
	}, 3*time.Second, 20*time.Millisecond)
}

func TestChatBusyAndValidation(t *testing.T) {
	f := &fakeLLM{hold: true, cancelled: make(chan struct{})}
	e := newEnv(t, f)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "POST", e.ts.URL+"/api/chat", strings.NewReader(`{"message":"first"}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	bufio.NewScanner(resp.Body).Scan() // событие start пришло — запрос занят

	r, _ := e.do(t, "POST", "/api/chat", `{"message":"second"}`)
	assert.Equal(t, http.StatusConflict, r.StatusCode)
	r, _ = e.do(t, "POST", "/api/chat/clear", `{}`)
	assert.Equal(t, http.StatusConflict, r.StatusCode)
	r, _ = e.do(t, "PUT", "/api/settings", `{"endpoint":"http://x/v1"}`)
	assert.Equal(t, http.StatusConflict, r.StatusCode)

	cancel()
	<-f.cancelled
	require.Eventually(t, func() bool {
		_, s := e.do(t, "GET", "/api/state", "")
		return strings.Contains(s, `"busy":false`)
	}, 3*time.Second, 20*time.Millisecond)

	r, _ = e.do(t, "POST", "/api/chat", `{"message":"   "}`)
	assert.Equal(t, http.StatusBadRequest, r.StatusCode)
	r, _ = e.do(t, "POST", "/api/chat", `{"message":"x","bogus":1}`)
	assert.Equal(t, http.StatusBadRequest, r.StatusCode, "неизвестные поля отклоняются")
}

func TestRetryWithoutHistory(t *testing.T) {
	e := newEnv(t, &fakeLLM{})
	r, body := e.do(t, "POST", "/api/chat", `{"retry":true}`)
	assert.Equal(t, http.StatusBadRequest, r.StatusCode)
	assert.Contains(t, body, "нечего повторять")
}

func TestClearHistory(t *testing.T) {
	e := newEnv(t, &fakeLLM{chunks: []llm.StreamChunk{{Content: "x"}, {Done: true}}})
	e.do(t, "POST", "/api/chat", `{"message":"hi"}`)
	r, _ := e.do(t, "POST", "/api/chat/clear", `{}`)
	assert.Equal(t, 200, r.StatusCode)
	_, s := e.do(t, "GET", "/api/state", "")
	assert.Contains(t, s, `"history":[]`)
}

// --- Настройки --------------------------------------------------------------

func TestSettingsRoundTripAndHotApply(t *testing.T) {
	var built []llm.Config
	f := &fakeLLM{}
	e := newEnv(t, f)
	e.srv.opts.NewProvider = func(c llm.Config) llm.LLMProvider { built = append(built, c); return f }

	// GET: ключ наружу не отдаётся; endpoint по умолчанию — встроенный
	// Ollama, поэтому ключ подставлен автоматически (авторегистрация).
	_, body := e.do(t, "GET", "/api/settings", "")
	assert.NotContains(t, body, "apiKey\":\"")
	assert.Contains(t, body, `"apiKeySet":true`)
	assert.Contains(t, body, `"apiKeyAuto":true`)

	put := `{"endpoint":"http://localhost:1234/v1","model":"local","apiKey":"sk-secret","maxTokens":512,
	  "timeoutSeconds":30,"temperature":0.5,"systemPrompt":"будь краток","streamUsage":true}`
	r, body := e.do(t, "PUT", "/api/settings", put)
	require.Equal(t, 200, r.StatusCode, body)
	assert.NotContains(t, body, "sk-secret")
	assert.Contains(t, body, `"apiKeySet":true`)

	// Применено без перезапуска.
	require.Len(t, built, 1)
	assert.Equal(t, "local", built[0].Model)
	assert.Equal(t, "sk-secret", built[0].APIKey)
	assert.Equal(t, 30*time.Second, built[0].Timeout)
	assert.Equal(t, 512, built[0].MaxTokens)

	// Записано в файл с правами 0600.
	info, err := os.Stat(e.path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	saved, err := llm.ReadFileConfig(e.path)
	require.NoError(t, err)
	assert.Equal(t, "sk-secret", saved.APIKey)
	assert.True(t, saved.StreamUsage)
	assert.Equal(t, "будь краток", saved.SystemPrompt)
	require.NotNil(t, saved.Temperature)

	// Пустой apiKey — «не менять»; clearApiKey — удалить.
	e.do(t, "PUT", "/api/settings", `{"endpoint":"http://localhost:1234/v1","model":"m2","timeoutSeconds":30}`)
	saved, _ = llm.ReadFileConfig(e.path)
	assert.Equal(t, "sk-secret", saved.APIKey)
	assert.Equal(t, "m2", saved.Model)
	e.do(t, "PUT", "/api/settings", `{"endpoint":"http://localhost:1234/v1","model":"m2","clearApiKey":true}`)
	saved, _ = llm.ReadFileConfig(e.path)
	assert.Empty(t, saved.APIKey)

	// Чат использует новые настройки (лимит и usage) в запросе.
	f.chunks = []llm.StreamChunk{{Content: "x"}, {Done: true}}
	e.do(t, "PUT", "/api/settings", `{"endpoint":"http://localhost:1234/v1","model":"m","maxTokens":77,"streamUsage":true}`)
	e.do(t, "POST", "/api/chat", `{"message":"hi"}`)
	f.mu.Lock()
	assert.Equal(t, 77, f.gotOpts.MaxTokens)
	assert.True(t, f.gotOpts.StreamUsage)
	f.mu.Unlock()
}

func TestSettingsValidation(t *testing.T) {
	e := newEnv(t, &fakeLLM{})
	// LoadConfig при старте создаёт файл со значениями по умолчанию,
	// поэтому сверяем содержимое: неверные настройки на диск не пишутся.
	before, err := os.ReadFile(e.path)
	require.NoError(t, err)
	for name, body := range map[string]string{
		"endpoint":    `{"endpoint":"ftp://x"}`,
		"negative":    `{"endpoint":"http://x/v1","maxTokens":-1}`,
		"timeout":     `{"endpoint":"http://x/v1","timeoutSeconds":99999}`,
		"temperature": `{"endpoint":"http://x/v1","temperature":5}`,
	} {
		r, resp := e.do(t, "PUT", "/api/settings", body)
		assert.Equal(t, http.StatusUnprocessableEntity, r.StatusCode, name+": "+resp)
	}
	after, err := os.ReadFile(e.path)
	require.NoError(t, err)
	assert.Equal(t, string(before), string(after), "неверные настройки на диск не пишутся")
}

func TestSettingsEnvOverridesNotPersisted(t *testing.T) {
	e := newEnv(t, &fakeLLM{})
	t.Setenv(llm.EnvAPIKey, "env-secret")
	t.Setenv(llm.EnvModel, "env-model")

	_, body := e.do(t, "GET", "/api/settings", "")
	assert.Contains(t, body, `"envOverrides":["apiKey","model"]`)

	e.do(t, "PUT", "/api/settings", `{"endpoint":"http://localhost:1234/v1","model":"typed","apiKey":"typed-key"}`)
	raw, err := os.ReadFile(e.path)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "env-secret", "значения из окружения не пишутся в файл")
	assert.NotContains(t, string(raw), "typed-key", "поля под окружением не редактируются")
	assert.NotContains(t, string(raw), "env-model")
	assert.Contains(t, string(raw), "localhost:1234")
}

// TestSettingsDecryptionFailed — файл настроек зашифрован другим
// мастер-паролем: сохранение отвечает 422 с кодом decryption_failed,
// чтобы UI мог запросить пароль заново.
func TestSettingsDecryptionFailed(t *testing.T) {
	e := newEnv(t, &fakeLLM{})
	t.Setenv(llm.EnvMasterPassword, "other-password")
	require.NoError(t, llm.SaveConfig(e.path, llm.Config{Endpoint: "http://localhost:1234/v1", APIKey: "sk-secret", Model: "m"}))
	t.Setenv(llm.EnvMasterPassword, "test-master")

	r, body := e.do(t, "PUT", "/api/settings", `{"endpoint":"http://localhost:1234/v1","model":"m","timeoutSeconds":30}`)
	assert.Equal(t, http.StatusUnprocessableEntity, r.StatusCode)
	assert.Contains(t, body, `"code":"decryption_failed"`)
	assert.Contains(t, body, llm.EnvMasterPassword)
}

func TestSettingsConnectionTest(t *testing.T) {
	e := newEnv(t, &fakeLLM{})
	_, body := e.do(t, "POST", "/api/settings/test", `{"endpoint":"http://x/v1","model":"m"}`)
	assert.Contains(t, body, `"ok":true`)
	assert.Contains(t, body, "fake-model")

	e2 := newEnv(t, &fakeLLM{chatErr: errors.New("401 unauthorized")})
	_, body = e2.do(t, "POST", "/api/settings/test", `{"endpoint":"http://x/v1","model":"m"}`)
	assert.Contains(t, body, `"ok":false`)
	assert.Contains(t, body, "401 unauthorized")

	r, _ := e.do(t, "POST", "/api/settings/test", `{"endpoint":"nope"}`)
	assert.Equal(t, http.StatusUnprocessableEntity, r.StatusCode)
	// Файл создан при старте со значениями по умолчанию; проверка
	// соединения не должна ничего дописывать.
	raw, err := os.ReadFile(e.path)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), `"nope"`, "проверка ничего не сохраняет")
}

// --- Безопасность и статика ---------------------------------------------------

func TestSecurityChecks(t *testing.T) {
	e := newEnv(t, &fakeLLM{})

	// Чужой Host (DNS rebinding).
	req, _ := http.NewRequest("GET", e.ts.URL+"/api/state", nil)
	req.Host = "evil.example.com"
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, http.StatusForbidden, resp.StatusCode)

	// Чужой Origin (CSRF).
	req, _ = http.NewRequest("POST", e.ts.URL+"/api/chat/clear", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://evil.example.com")
	resp, err = http.DefaultClient.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, http.StatusForbidden, resp.StatusCode)

	// Не JSON.
	req, _ = http.NewRequest("POST", e.ts.URL+"/api/chat/clear", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "text/plain")
	resp, err = http.DefaultClient.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, http.StatusUnsupportedMediaType, resp.StatusCode)

	// Тот же Origin разрешён; заголовки безопасности на месте.
	req, _ = http.NewRequest("POST", e.ts.URL+"/api/chat/clear", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", e.ts.URL)
	resp, err = http.DefaultClient.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, 200, resp.StatusCode)
	assert.Contains(t, resp.Header.Get("Content-Security-Policy"), "default-src 'self'")

	// Слишком большое тело.
	big := `{"message":"` + strings.Repeat("a", maxBodyBytes+10) + `"}`
	r, _ := e.do(t, "POST", "/api/chat", big)
	assert.Equal(t, http.StatusRequestEntityTooLarge, r.StatusCode)
}

func TestLoopbackHelpers(t *testing.T) {
	for _, h := range []string{"localhost:8080", "127.0.0.1:1", "[::1]:80", "LOCALHOST"} {
		assert.True(t, isLoopbackHost(h), h)
	}
	for _, h := range []string{"example.com", "10.0.0.5:80", "0.0.0.0:80"} {
		assert.False(t, isLoopbackHost(h), h)
	}
	assert.True(t, IsLoopbackAddr("127.0.0.1:8080"))
	assert.True(t, IsLoopbackAddr("localhost:8080"))
	assert.False(t, IsLoopbackAddr(":8080"))
	assert.False(t, IsLoopbackAddr("0.0.0.0:8080"))
}

func TestStaticAssets(t *testing.T) {
	e := newEnv(t, &fakeLLM{})
	for path, want := range map[string]string{
		"/":          "Workplace",
		"/app.js":    "EventSource" + "", // заменено ниже
		"/style.css": "--accent",
		"/healthz":   "ok",
	} {
		if path == "/app.js" {
			want = "/api/chat"
		}
		r, body := e.do(t, "GET", path, "")
		assert.Equal(t, 200, r.StatusCode, path)
		assert.Contains(t, body, want, path)
	}
}

// --- Сохранение истории ---------------------------------------------------------

func newHistoryEnv(t *testing.T, f *fakeLLM, histPath string) *env {
	t.Helper()
	for _, k := range []string{llm.EnvEndpoint, llm.EnvAPIKey, llm.EnvModel, llm.EnvMaxTokens, llm.EnvStreamUsage} {
		t.Setenv(k, "")
	}
	s, err := New(Options{
		ConfigPath:  filepath.Join(t.TempDir(), "llm.json"),
		HistoryPath: histPath,
		NewProvider: func(llm.Config) llm.LLMProvider { return f },
	})
	require.NoError(t, err)
	ts := httptest.NewServer(s)
	t.Cleanup(ts.Close)
	return &env{srv: s, ts: ts, llm: f}
}

func TestHistorySurvivesRestart(t *testing.T) {
	hist := filepath.Join(t.TempDir(), "sub", "chat.json")
	f := &fakeLLM{chunks: []llm.StreamChunk{{Content: "ответ"}, {Done: true}}}

	e1 := newHistoryEnv(t, f, hist)
	e1.do(t, "POST", "/api/chat", `{"message":"вопрос"}`)

	info, err := os.Stat(hist)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	// «Перезапуск»: новый сервер читает тот же файл.
	e2 := newHistoryEnv(t, f, hist)
	_, state := e2.do(t, "GET", "/api/state", "")
	assert.Contains(t, state, "вопрос")
	assert.Contains(t, state, "ответ")

	// Новый вопрос уходит в LLM вместе с загруженным контекстом.
	e2.do(t, "POST", "/api/chat", `{"message":"ещё"}`)
	f.mu.Lock()
	assert.Len(t, f.gotHist, 3)
	assert.Equal(t, "вопрос", f.gotHist[0].Content)
	f.mu.Unlock()

	// Очистка удаляет файл, и после перезапуска история пуста.
	e2.do(t, "POST", "/api/chat/clear", `{}`)
	_, err = os.Stat(hist)
	assert.True(t, os.IsNotExist(err))
	e3 := newHistoryEnv(t, f, hist)
	_, state = e3.do(t, "GET", "/api/state", "")
	assert.Contains(t, state, `"history":[]`)
}

func TestHistoryKeepsPartialAnswerAndQuestionOnCancel(t *testing.T) {
	hist := filepath.Join(t.TempDir(), "chat.json")
	f := &fakeLLM{chunks: []llm.StreamChunk{{Content: "раз"}}, hold: true, cancelled: make(chan struct{})}
	e := newHistoryEnv(t, f, hist)

	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "POST", e.ts.URL+"/api/chat", strings.NewReader(`{"message":"q"}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		if strings.HasPrefix(sc.Text(), "event: token") {
			break
		}
	}
	cancel()
	<-f.cancelled

	require.Eventually(t, func() bool {
		saved := loadHistory(hist)
		return len(saved) == 2 && saved[1].Content == "раз"
	}, 3*time.Second, 20*time.Millisecond)
}

func TestHistoryCorruptFileIsSetAside(t *testing.T) {
	hist := filepath.Join(t.TempDir(), "chat.json")
	require.NoError(t, os.WriteFile(hist, []byte("{не json"), 0o600))

	e := newHistoryEnv(t, &fakeLLM{}, hist)
	_, state := e.do(t, "GET", "/api/state", "")
	assert.Contains(t, state, `"history":[]`)

	_, err := os.Stat(hist + ".corrupt")
	assert.NoError(t, err, "повреждённый файл сохранён для разбора")
	_, err = os.Stat(hist)
	assert.True(t, os.IsNotExist(err))
}

func TestHistoryTrimAndFilter(t *testing.T) {
	var long []llm.Message
	for i := 0; i < maxHistoryMessages; i++ {
		long = append(long, llm.Message{Role: "user", Content: "u"}, llm.Message{Role: "assistant", Content: "a"})
	}
	got := trimHistory(long)
	assert.LessOrEqual(t, len(got), maxHistoryMessages)
	assert.Equal(t, "user", got[0].Role, "история начинается с вопроса")

	// Лишние роли и пустые сообщения при загрузке отбрасываются.
	path := filepath.Join(t.TempDir(), "h.json")
	raw := `{"version":1,"messages":[{"role":"system","content":"x"},{"role":"user","content":"ok"},{"role":"assistant","content":""}]}`
	require.NoError(t, os.WriteFile(path, []byte(raw), 0o600))
	assert.Equal(t, []llm.Message{{Role: "user", Content: "ok"}}, loadHistory(path))

	// Неподдерживаемая версия — как повреждённый файл.
	require.NoError(t, os.WriteFile(path, []byte(`{"version":99,"messages":[]}`), 0o600))
	assert.Empty(t, loadHistory(path))
}

func TestNoHistoryPathMeansMemoryOnly(t *testing.T) {
	e := newHistoryEnv(t, &fakeLLM{chunks: []llm.StreamChunk{{Content: "x"}, {Done: true}}}, "")
	e.do(t, "POST", "/api/chat", `{"message":"hi"}`)
	_, state := e.do(t, "GET", "/api/state", "")
	assert.Contains(t, state, "hi")
}
