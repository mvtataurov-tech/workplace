package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
)

const okBody = `{"id":"1","model":"mock","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":3}}`

var hello = []Message{{Role: "user", Content: "hi"}}

// scripted — сервер, отвечающий по сценарию; записывает запросы.
type scripted struct {
	mu       sync.Mutex
	handlers []http.HandlerFunc
	models   []string
	bodies   []string
	calls    int
}

func (s *scripted) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var req struct {
		Model string `json:"model"`
	}
	_ = json.Unmarshal(body, &req)

	s.mu.Lock()
	i := s.calls
	s.calls++
	s.models = append(s.models, req.Model)
	s.bodies = append(s.bodies, string(body))
	h := s.handlers[len(s.handlers)-1]
	if i < len(s.handlers) {
		h = s.handlers[i]
	}
	s.mu.Unlock()
	h(w, r)
}

func okHandler(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(okBody))
}

func errHandler(status int, body string, headers ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		for i := 0; i+1 < len(headers); i += 2 {
			w.Header().Set(headers[i], headers[i+1])
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
}

// retryClient создаёт клиент к сценарному серверу; ожидания не выполняются,
// а записываются в delays; события — в events.
func retryClient(t *testing.T, cfg Config, handlers ...http.HandlerFunc) (*LLMClient, *scripted, *[]time.Duration, *[]Event) {
	t.Helper()
	sc := &scripted{handlers: handlers}
	srv := httptest.NewServer(sc)
	t.Cleanup(srv.Close)

	if cfg.Model == "" {
		cfg.Model = "main-model"
	}
	cfg.Endpoint, cfg.APIKey = srv.URL+"/v1", "test-key"
	client := NewLLMClient(cfg)

	var delays []time.Duration
	var events []Event
	client.sleep = func(_ context.Context, d time.Duration) error {
		delays = append(delays, d)
		return nil
	}
	client.SetEventHandler(func(e Event) { events = append(events, e) })
	return client, sc, &delays, &events
}

func kinds(events []Event) []EventKind {
	var out []EventKind
	for _, e := range events {
		out = append(out, e.Kind)
	}
	return out
}

// timeoutTransport — транспорт, у которого первые failures запросов
// завершаются таймаутом (как мок RoundTrip из задания).
type timeoutTransport struct {
	failures int
	calls    int
	next     http.RoundTripper
}

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

func (t *timeoutTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	t.calls++
	if t.calls <= t.failures {
		return nil, timeoutErr{}
	}
	return t.next.RoundTrip(r)
}

func TestRetryOnTimeout(t *testing.T) {
	sc := &scripted{handlers: []http.HandlerFunc{okHandler}}
	srv := httptest.NewServer(sc)
	defer srv.Close()

	tr := &timeoutTransport{failures: 2, next: http.DefaultTransport}
	client := NewLLMClient(Config{Endpoint: srv.URL + "/v1", APIKey: "k", Model: "m", Transport: tr})
	var delays []time.Duration
	client.sleep = func(_ context.Context, d time.Duration) error { delays = append(delays, d); return nil }

	response, err := client.Chat(context.Background(), hello, ChatOptions{})
	assert.NoError(t, err)
	require.NotNil(t, response)
	assert.Equal(t, "ok", response.Content)
	assert.Equal(t, 3, tr.calls)
	assert.Equal(t, []time.Duration{time.Second, 2 * time.Second}, delays, "экспоненциальная задержка 1s, 2s")
}

func TestRetryOnServerError(t *testing.T) {
	client, sc, delays, events := retryClient(t, Config{},
		errHandler(502, `{"error":{"message":"bad gateway"}}`),
		errHandler(503, `{"error":{"message":"overloaded"}}`),
		okHandler)

	resp, err := client.Chat(context.Background(), hello, ChatOptions{})
	require.NoError(t, err)
	assert.Equal(t, "ok", resp.Content)
	assert.Equal(t, 3, sc.calls)
	assert.Equal(t, []time.Duration{time.Second, 2 * time.Second}, *delays)
	assert.Equal(t, []EventKind{EventRetry, EventRetry}, kinds(*events))
	assert.Contains(t, (*events)[0].Message(), "Ошибка сервера (502)")
	assert.Contains(t, (*events)[0].Message(), "1 сек.")
}

func TestRetryGivesUpAfterMaxAttempts(t *testing.T) {
	client, sc, delays, events := retryClient(t, Config{},
		errHandler(500, `{"error":{"message":"boom"}}`))

	_, err := client.Chat(context.Background(), hello, ChatOptions{})
	require.Error(t, err)
	assert.Equal(t, 3, sc.calls, "максимум 3 попытки")
	assert.Len(t, *delays, 2)
	assert.Contains(t, err.Error(), "попыток: 3")
	assert.Equal(t, EventFailed, (*events)[len(*events)-1].Kind)
}

func TestRetryDelayCapAndConfig(t *testing.T) {
	cfg := Config{Retry: &RetryConfig{MaxAttempts: 5, InitialDelay: Duration(time.Second), MaxDelay: Duration(3 * time.Second)}}
	client, sc, delays, _ := retryClient(t, cfg, errHandler(500, `{}`))

	_, err := client.Chat(context.Background(), hello, ChatOptions{})
	require.Error(t, err)
	assert.Equal(t, 5, sc.calls)
	assert.Equal(t, []time.Duration{time.Second, 2 * time.Second, 3 * time.Second, 3 * time.Second}, *delays, "потолок max_delay")
}

func TestBackoffSequence(t *testing.T) {
	r := (&RetryConfig{MaxAttempts: 6, MaxDelay: Duration(8 * time.Second)}).Effective()
	var got []time.Duration
	for i := 1; i <= 5; i++ {
		got = append(got, r.backoff(i))
	}
	assert.Equal(t, []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 8 * time.Second}, got)

	def := (*RetryConfig)(nil).Effective()
	assert.Equal(t, 3, def.MaxAttempts)
	assert.Equal(t, time.Second, def.InitialDelay.D())
	assert.Equal(t, 8*time.Second, def.MaxDelay.D())
}

func TestNoRetryOnClientErrors(t *testing.T) {
	for _, status := range []int{400, 401, 403} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			client, sc, delays, _ := retryClient(t, Config{}, errHandler(status, `{"error":{"message":"nope","code":"x"}}`))
			_, err := client.Chat(context.Background(), hello, ChatOptions{})
			require.Error(t, err)
			assert.Equal(t, 1, sc.calls)
			assert.Empty(t, *delays)
		})
	}
}

func TestRetryDisabledWithOneAttempt(t *testing.T) {
	client, sc, _, _ := retryClient(t, Config{Retry: &RetryConfig{MaxAttempts: 1}}, errHandler(500, `{}`))
	_, err := client.Chat(context.Background(), hello, ChatOptions{})
	require.Error(t, err)
	assert.Equal(t, 1, sc.calls)
}

func TestRetryOnRateLimit(t *testing.T) {
	client, sc, delays, events := retryClient(t, Config{},
		errHandler(429, `{"error":{"message":"slow down","type":"requests","code":"rate_limit_exceeded"}}`, "Retry-After", "5"),
		okHandler)

	response, err := client.Chat(context.Background(), hello, ChatOptions{})
	assert.NoError(t, err)
	require.NotNil(t, response)
	assert.Equal(t, 2, sc.calls)
	assert.Equal(t, []time.Duration{5 * time.Second}, *delays, "ждём Retry-After")

	require.Len(t, *events, 1)
	assert.Equal(t, EventRateLimit, (*events)[0].Kind)
	assert.Contains(t, (*events)[0].Message(), "Превышен лимит, ждем 5 сек.")
}

func TestRateLimitWithoutRetryAfterUsesBackoff(t *testing.T) {
	client, _, delays, _ := retryClient(t, Config{}, errHandler(429, `{"error":{"message":"slow"}}`), okHandler)
	_, err := client.Chat(context.Background(), hello, ChatOptions{})
	require.NoError(t, err)
	assert.Equal(t, []time.Duration{time.Second}, *delays)
}

func TestRateLimitRetryAfterTooLong(t *testing.T) {
	client, sc, delays, _ := retryClient(t, Config{},
		errHandler(429, `{"error":{"message":"slow"}}`, "Retry-After", "3600"))
	_, err := client.Chat(context.Background(), hello, ChatOptions{})
	require.Error(t, err)
	assert.Equal(t, 1, sc.calls)
	assert.Empty(t, *delays)
	assert.Contains(t, err.Error(), "подождать")
}

func TestQuotaExceededIsNotRetried(t *testing.T) {
	client, sc, _, _ := retryClient(t, Config{},
		errHandler(429, `{"error":{"message":"You exceeded your current quota","type":"insufficient_quota","code":"insufficient_quota"}}`))
	_, err := client.Chat(context.Background(), hello, ChatOptions{})
	require.Error(t, err)
	assert.Equal(t, 1, sc.calls)
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	d, ok := ParseRetryAfter("7", now)
	assert.True(t, ok)
	assert.Equal(t, 7*time.Second, d)

	d, ok = ParseRetryAfter(now.Add(30*time.Second).Format(http.TimeFormat), now)
	assert.True(t, ok)
	assert.Equal(t, 30*time.Second, d)

	for _, bad := range []string{"", "скоро", "-3"} {
		_, ok = ParseRetryAfter(bad, now)
		assert.False(t, ok, bad)
	}
}

func TestContextTooLargeIsTruncatedAndRetried(t *testing.T) {
	long := strings.Repeat("слово ", 4000) // ≈ 8000 оценочных токенов
	msgs := []Message{
		{Role: "user", Content: "старое сообщение"},
		{Role: "assistant", Content: "старый ответ"},
		{Role: "user", Content: long},
	}
	client, sc, delays, events := retryClient(t, Config{},
		errHandler(400, `{"error":{"message":"This model's maximum context length is 4097 tokens. However, your messages resulted in 9000 tokens.","type":"invalid_request_error","code":"context_length_exceeded"}}`),
		okHandler)

	resp, err := client.Chat(context.Background(), msgs, ChatOptions{})
	require.NoError(t, err)
	assert.Equal(t, "ok", resp.Content)
	assert.Equal(t, 2, sc.calls)
	assert.Empty(t, *delays, "обрезка не ждёт")

	require.Len(t, *events, 1)
	ev := (*events)[0]
	assert.Equal(t, EventTruncate, ev.Kind)
	assert.Positive(t, ev.Tokens)
	assert.LessOrEqual(t, ev.Tokens, 4097)
	assert.Contains(t, ev.Message(), fmt.Sprintf("Контекст обрезан до %d токенов", ev.Tokens))

	assert.Less(t, len(sc.bodies[1]), len(sc.bodies[0]), "второй запрос короче первого")
	assert.NotContains(t, sc.bodies[1], "старое сообщение")
	assert.Contains(t, sc.bodies[1], "контекст обрезан")
}

func TestContextTooLargeGivesUpWhenNothingToCut(t *testing.T) {
	client, sc, _, _ := retryClient(t, Config{},
		errHandler(400, `{"error":{"message":"maximum context length is 4097 tokens","code":"context_length_exceeded"}}`))
	_, err := client.Chat(context.Background(), []Message{{Role: "user", Content: "коротко"}}, ChatOptions{})
	require.Error(t, err)
	assert.LessOrEqual(t, sc.calls, 1+maxTruncations)
}

func TestFallbackModelAfterRetries(t *testing.T) {
	cfg := Config{Model: "gpt-4", FallbackModel: "gpt-3.5-turbo"}
	client, sc, delays, events := retryClient(t, cfg,
		errHandler(503, `{"error":{"message":"unavailable"}}`),
		errHandler(503, `{"error":{"message":"unavailable"}}`),
		errHandler(503, `{"error":{"message":"unavailable"}}`),
		okHandler)

	resp, err := client.Chat(context.Background(), hello, ChatOptions{})
	require.NoError(t, err)
	assert.Equal(t, "ok", resp.Content)
	assert.Equal(t, []string{"gpt-4", "gpt-4", "gpt-4", "gpt-3.5-turbo"}, sc.models)
	assert.Len(t, *delays, 2)

	last := (*events)[len(*events)-1]
	assert.Equal(t, EventFallback, last.Kind)
	assert.Equal(t, "Модель gpt-4 недоступна, переключаюсь на gpt-3.5-turbo", last.Message())
}

func TestFallbackModelWhenModelNotFound(t *testing.T) {
	cfg := Config{Model: "gpt-4", FallbackModel: "gpt-3.5-turbo"}
	client, sc, delays, _ := retryClient(t, cfg,
		errHandler(404, `{"error":{"message":"The model gpt-4 does not exist","code":"model_not_found"}}`),
		okHandler)

	_, err := client.Chat(context.Background(), hello, ChatOptions{})
	require.NoError(t, err)
	assert.Equal(t, []string{"gpt-4", "gpt-3.5-turbo"}, sc.models, "без лишних повторов")
	assert.Empty(t, *delays)
}

func TestFallbackNotUsedForAuthErrors(t *testing.T) {
	cfg := Config{Model: "gpt-4", FallbackModel: "gpt-3.5-turbo"}
	client, sc, _, _ := retryClient(t, cfg, errHandler(401, `{"error":{"message":"bad key","code":"invalid_api_key"}}`))
	_, err := client.Chat(context.Background(), hello, ChatOptions{})
	require.Error(t, err)
	assert.Equal(t, []string{"gpt-4"}, sc.models)
}

func TestFallbackAlsoFailing(t *testing.T) {
	cfg := Config{Model: "a", FallbackModel: "b", Retry: &RetryConfig{MaxAttempts: 2}}
	client, sc, _, _ := retryClient(t, cfg, errHandler(500, `{}`))
	_, err := client.Chat(context.Background(), hello, ChatOptions{})
	require.Error(t, err)
	assert.Equal(t, []string{"a", "a", "b", "b"}, sc.models)
}

func TestCancelDuringRetryWaitStops(t *testing.T) {
	client, sc, _, _ := retryClient(t, Config{}, errHandler(500, `{}`))
	ctx, cancel := context.WithCancel(context.Background())
	client.sleep = func(ctx context.Context, _ time.Duration) error { cancel(); return ctx.Err() }

	_, err := client.Chat(ctx, hello, ChatOptions{})
	require.Error(t, err)
	assert.Equal(t, 1, sc.calls)
	assert.True(t, errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "отменён"), err.Error())
}

func TestRealSleepIsInterruptible(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := sleepCtx(ctx, 5*time.Second)
	assert.Error(t, err)
	assert.Less(t, time.Since(start), time.Second)
}

func TestOnEventPerRequest(t *testing.T) {
	client, _, _, _ := retryClient(t, Config{}, errHandler(500, `{}`), okHandler)
	var got []Event
	_, err := client.Chat(context.Background(), hello, ChatOptions{OnEvent: func(e Event) { got = append(got, e) }})
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, EventRetry, got[0].Kind)
}

func TestStreamRetriesOnConnect(t *testing.T) {
	sse := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"привет\"}}]}\n\ndata: [DONE]\n\n")
	}
	client, sc, delays, events := retryClient(t, Config{}, errHandler(429, `{"error":{"message":"slow"}}`, "Retry-After", "2"), sse)

	ch, err := client.Stream(context.Background(), hello, ChatOptions{})
	require.NoError(t, err)
	var text string
	for c := range ch {
		require.NoError(t, c.Err)
		text += c.Content
	}
	assert.Equal(t, "привет", text)
	assert.Equal(t, 2, sc.calls)
	assert.Equal(t, []time.Duration{2 * time.Second}, *delays)
	assert.Equal(t, []EventKind{EventRateLimit}, kinds(*events))
}

func TestFileLogger(t *testing.T) {
	path := filepath.Join(t.TempDir(), "logs", "llm.log")
	logger, err := NewFileLogger(path)
	require.NoError(t, err)
	defer logger.Close()

	client, _, _, _ := retryClient(t, Config{Model: "gpt-4", FallbackModel: "gpt-3.5-turbo"},
		errHandler(500, `{"error":{"message":"bad key sk-abcdef123456789 here"}}`),
		errHandler(500, `{}`), errHandler(500, `{}`), okHandler)
	client.SetLogger(logger)

	_, err = client.Chat(context.Background(), hello, ChatOptions{})
	require.NoError(t, err)

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	log := string(data)
	assert.Contains(t, log, "[WARN] retry op=chat model=gpt-4 attempt=1/3 delay=1s")
	assert.Contains(t, log, "fallback")
	assert.Contains(t, log, "next_model=gpt-3.5-turbo")
	assert.NotContains(t, log, "sk-abcdef123456789", "ключи маскируются")
	assert.Contains(t, log, "***")

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

func TestApplyProjectConfig(t *testing.T) {
	t.Setenv(EnvModel, "")
	base := Config{Model: "json-model", FallbackModel: "x"}
	path := writeYAML(t, `
theme: dark
llm:
  model: gpt-4
  fallback_model: gpt-3.5-turbo
  retry:
    max_attempts: 4
    initial_delay: 500ms
    max_delay: 4s
`)
	cfg, err := ApplyProjectConfig(base, path)
	require.NoError(t, err)
	assert.Equal(t, "gpt-4", cfg.Model)
	assert.Equal(t, "gpt-3.5-turbo", cfg.FallbackModel)
	require.NotNil(t, cfg.Retry)
	eff := cfg.Retry.Effective()
	assert.Equal(t, 4, eff.MaxAttempts)
	assert.Equal(t, 500*time.Millisecond, eff.InitialDelay.D())
	assert.Equal(t, 4*time.Second, eff.MaxDelay.D())

	// Окружение главнее YAML для модели.
	t.Setenv(EnvModel, "env-model")
	cfg, err = ApplyProjectConfig(base, path)
	require.NoError(t, err)
	assert.Equal(t, "json-model", cfg.Model)

	// Нет файла / секции — без изменений.
	cfg, err = ApplyProjectConfig(base, filepath.Join(t.TempDir(), "нет.yaml"))
	require.NoError(t, err)
	assert.Equal(t, base.Model, cfg.Model)
	cfg, err = ApplyProjectConfig(base, writeYAML(t, "theme: dark\n"))
	require.NoError(t, err)
	assert.Nil(t, cfg.Retry)

	// Ошибки.
	_, err = ApplyProjectConfig(base, writeYAML(t, "llm:\n  retry:\n    initial_delay: быстро\n"))
	require.Error(t, err)
	_, err = ApplyProjectConfig(base, writeYAML(t, "llm:\n  retry:\n    max_attempts: 99\n"))
	require.Error(t, err)
}

func TestRetryConfigJSON(t *testing.T) {
	path := filepath.Join(t.TempDir(), "llm.json")
	require.NoError(t, os.WriteFile(path, []byte(`{"endpoint":"http://x/v1","model":"m","fallbackModel":"f","retry":{"maxAttempts":2,"initialDelay":"2s","maxDelay":"6s"}}`), 0o600))
	cfg, err := LoadConfig(path)
	require.NoError(t, err)
	assert.Equal(t, "f", cfg.FallbackModel)
	require.NotNil(t, cfg.Retry)
	assert.Equal(t, 2, cfg.Retry.MaxAttempts)
	assert.Equal(t, 2*time.Second, cfg.Retry.InitialDelay.D())

	out := filepath.Join(t.TempDir(), "saved.json")
	require.NoError(t, SaveConfig(out, cfg))
	back, err := ReadFileConfig(out)
	require.NoError(t, err)
	assert.Equal(t, cfg.Retry, back.Retry)
	assert.Equal(t, "f", back.FallbackModel)
}

func TestTruncateMessages(t *testing.T) {
	msgs := []Message{
		{Role: "system", Content: "правила"},
		{Role: "user", Content: "первый"},
		{Role: "assistant", Content: "ответ"},
		{Role: "user", Content: strings.Repeat("я", 3000)},
	}
	out, tokens, ok := truncateMessages(msgs, 400)
	require.True(t, ok)
	assert.LessOrEqual(t, tokens, 450)
	assert.Equal(t, "system", out[0].Role, "системное сообщение остаётся")
	assert.Equal(t, "user", out[len(out)-1].Role, "последнее сообщение остаётся")
	assert.Len(t, msgs, 4, "исходный срез не изменён")

	_, _, ok = truncateMessages([]Message{{Role: "user", Content: "мало"}}, 1000)
	assert.False(t, ok)
}

func TestEventMessages(t *testing.T) {
	assert.Equal(t, "Превышен лимит, ждем 5 сек. (попытка 2 из 3)",
		Event{Kind: EventRateLimit, Delay: 5 * time.Second, Attempt: 1, MaxAttempts: 3}.Message())
	assert.Contains(t, Event{Kind: EventRetry, Err: errors.New("x"), Delay: time.Second, Attempt: 1, MaxAttempts: 3}.Message(), "Повтор через 1 сек.")
	assert.Contains(t, Event{Kind: EventCacheHit, Tokens: 42}.Message(), "42")
}
