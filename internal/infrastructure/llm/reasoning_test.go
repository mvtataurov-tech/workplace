package llm

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func feedAll(parts ...string) (content, reasoning string) {
	var s thinkSplitter
	var c, r strings.Builder
	for _, p := range parts {
		a, b := s.Feed(p)
		c.WriteString(a)
		r.WriteString(b)
	}
	a, b := s.Flush()
	c.WriteString(a)
	r.WriteString(b)
	return c.String(), r.String()
}

func TestThinkSplitter(t *testing.T) {
	c, r := feedAll("<think>\nрассуждаю\n</think>\n\nОтвет")
	assert.Equal(t, "Ответ", c, "пробелы после блока рассуждений срезаются")
	assert.Equal(t, "\nрассуждаю\n", r)

	// Теги разрезаны между фрагментами.
	c, r = feedAll("При", "вет <thi", "nk>мысль</th", "ink> конец")
	assert.Equal(t, "Привет конец", strings.Replace(c, "Привет  ", "Привет ", 1))
	assert.Equal(t, "мысль", r)

	// Без тегов текст не меняется, «<» в обычном тексте не теряется.
	c, r = feedAll("a < b и c <d")
	assert.Equal(t, "a < b и c <d", c)
	assert.Empty(t, r)

	// Незакрытый блок: всё — рассуждения.
	c, r = feedAll("<think>долго думаю")
	assert.Empty(t, c)
	assert.Equal(t, "долго думаю", r)

	// Лишний закрывающий тег убирается.
	c, _ = feedAll("ответ</think>")
	assert.Equal(t, "ответ", c)

	c, r = feedAll("<thinking>x</thinking>y")
	assert.Equal(t, "y", c)
	assert.Equal(t, "x", r)
}

func TestSplitReasoning(t *testing.T) {
	c, r := SplitReasoning("<think>a</think>\nb")
	assert.Equal(t, "b", c)
	assert.Equal(t, "a", r)

	// Открывающий тег был в шаблоне промпта: остался только закрывающий.
	c, r = SplitReasoning("рассуждение\n</think>\n\nответ")
	assert.Equal(t, "ответ", c)
	assert.Equal(t, "рассуждение", r)

	c, r = SplitReasoning("просто ответ")
	assert.Equal(t, "просто ответ", c)
	assert.Empty(t, r)
}

// lmStudio — имитация LM Studio: потоковые и обычные ответы, /v1/models.
func lmStudio(t *testing.T, stream string, nonStream string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/models") {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"data":[{"id":"qwen3-8b"},{"id":"llama-3"}]}`)
			return
		}
		if strings.Contains(stream, "data:") && r.Header.Get("Accept") == "text/event-stream" {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, stream)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, nonStream)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func collect(t *testing.T, ch <-chan StreamChunk) (content, reasoning string, last StreamChunk) {
	t.Helper()
	for c := range ch {
		content += c.Content
		reasoning += c.Reasoning
		if c.Done {
			last = c
		}
	}
	return
}

func TestStreamReasoningContent(t *testing.T) {
	srv := lmStudio(t, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"Думаю\"}}]}\n\n"+
		"data: {\"choices\":[{\"delta\":{\"reasoning_content\":\" ещё\"}}]}\n\n"+
		"data: {\"choices\":[{\"delta\":{\"content\":\"Ответ\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n", "")
	c := NewLLMClient(Config{Endpoint: srv.URL + "/v1"}, NewCache(t.TempDir()))

	ch, err := c.Stream(context.Background(), hello, ChatOptions{})
	require.NoError(t, err)
	content, reasoning, last := collect(t, ch)
	assert.Equal(t, "Ответ", content)
	assert.Equal(t, "Думаю ещё", reasoning)
	assert.Equal(t, "stop", last.FinishReason)
	assert.NoError(t, last.Err)

	// В кэш попадает только ответ, без рассуждений.
	ch, err = c.Stream(context.Background(), hello, ChatOptions{})
	require.NoError(t, err)
	content, reasoning, _ = collect(t, ch)
	assert.Equal(t, "Ответ", content)
	assert.Empty(t, reasoning)
}

func TestStreamThinkTagsInContent(t *testing.T) {
	srv := lmStudio(t, "data: {\"choices\":[{\"delta\":{\"content\":\"<think>раз\"}}]}\n\n"+
		"data: {\"choices\":[{\"delta\":{\"content\":\"мышляю</thi\"}}]}\n\n"+
		"data: {\"choices\":[{\"delta\":{\"content\":\"nk>\\n\\nОтвет\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n", "")
	c := NewLLMClient(Config{Endpoint: srv.URL + "/v1"})
	ch, err := c.Stream(context.Background(), hello, ChatOptions{})
	require.NoError(t, err)
	content, reasoning, _ := collect(t, ch)
	assert.Equal(t, "Ответ", content)
	assert.Equal(t, "размышляю", reasoning)
}

func TestStreamLimitExhaustedByReasoning(t *testing.T) {
	srv := lmStudio(t, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"долго\"},\"finish_reason\":\"length\"}]}\n\ndata: [DONE]\n\n", "")
	c := NewLLMClient(Config{Endpoint: srv.URL + "/v1"})
	ch, err := c.Stream(context.Background(), hello, ChatOptions{})
	require.NoError(t, err)
	content, reasoning, last := collect(t, ch)
	assert.Empty(t, content)
	assert.Equal(t, "долго", reasoning)
	require.Error(t, last.Err)
	assert.ErrorIs(t, last.Err, ErrLimitExhausted)
	assert.Contains(t, last.Err.Error(), "на рассуждениях")
	assert.Equal(t, "length", last.FinishReason)
}

func TestChatReasoning(t *testing.T) {
	srv := lmStudio(t, "", `{"model":"qwen3","choices":[{"message":{"role":"assistant","content":"Ответ","reasoning_content":"мысли"},"finish_reason":"stop"}]}`)
	c := NewLLMClient(Config{Endpoint: srv.URL + "/v1"})
	resp, err := c.Chat(context.Background(), hello, ChatOptions{})
	require.NoError(t, err)
	assert.Equal(t, "Ответ", resp.Content)
	assert.Equal(t, "мысли", resp.Reasoning)

	srv = lmStudio(t, "", `{"choices":[{"message":{"role":"assistant","content":"<think>мысли</think>\n\nОтвет"},"finish_reason":"stop"}]}`)
	resp, err = NewLLMClient(Config{Endpoint: srv.URL + "/v1"}).Chat(context.Background(), hello, ChatOptions{})
	require.NoError(t, err)
	assert.Equal(t, "Ответ", resp.Content)
	assert.Equal(t, "мысли", resp.Reasoning)

	srv = lmStudio(t, "", `{"choices":[{"message":{"role":"assistant","content":"","reasoning_content":"мысли"},"finish_reason":"length"}]}`)
	_, err = NewLLMClient(Config{Endpoint: srv.URL + "/v1"}).Chat(context.Background(), hello, ChatOptions{})
	assert.ErrorIs(t, err, ErrLimitExhausted)
}

func TestListModels(t *testing.T) {
	srv := lmStudio(t, "", "")
	var p LLMProvider = NewLLMClient(Config{Endpoint: srv.URL + "/v1"})
	lister, ok := p.(ModelLister)
	require.True(t, ok)
	ids, err := lister.ListModels(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []string{"llama-3", "qwen3-8b"}, ids)
}

func TestLocalEndpointDefaultTimeout(t *testing.T) {
	for _, u := range []string{"http://localhost:1234/v1", "http://127.0.0.1:1234/v1", "http://192.168.1.5:1234/v1", "http://[::1]:1234/v1", "http://mac.local:1234/v1"} {
		assert.True(t, IsLocalEndpoint(u), u)
		assert.Equal(t, DefaultLocalTimeout, Config{Endpoint: u}.WithDefaults().Timeout, u)
	}
	assert.False(t, IsLocalEndpoint("https://api.openai.com/v1"))
	assert.Equal(t, DefaultTimeout, Config{Endpoint: "https://api.openai.com/v1"}.WithDefaults().Timeout)
	assert.Equal(t, 30*time.Second, Config{Endpoint: "http://localhost:1234/v1", TimeoutSeconds: 30}.WithDefaults().Timeout, "явный таймаут важнее")
}

func TestOSeriesUsesMaxCompletionTokens(t *testing.T) {
	c := NewLLMClient(Config{Model: "o3-mini", MaxTokens: 500})
	req := c.buildRequest(hello, ChatOptions{})
	assert.Equal(t, 500, req.MaxCompletionTokens)
	assert.Zero(t, req.MaxTokens)

	req = NewLLMClient(Config{Model: "qwen3", MaxTokens: 500}).buildRequest(hello, ChatOptions{})
	assert.Equal(t, 500, req.MaxTokens)
}
