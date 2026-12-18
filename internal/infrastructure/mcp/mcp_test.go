package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

func fastRetry(n int) *llm.RetryConfig {
	return &llm.RetryConfig{MaxAttempts: n, InitialDelay: llm.Duration(time.Millisecond), MaxDelay: llm.Duration(2 * time.Millisecond)}
}

func svc(url string) ServiceConfig {
	return ServiceConfig{Enabled: true, URL: url, AuthType: "basic", Username: "user@company.com", Token: "secret-token"}
}

func newJira(t *testing.T, h http.HandlerFunc) (*Jira, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	j, err := NewJira(JiraConfig{ServiceConfig: svc(srv.URL + "/rest/api/3"), ProjectKey: "WP"}, fastRetry(3))
	require.NoError(t, err)
	return j, srv
}

func newConfluence(t *testing.T, h http.HandlerFunc) *Confluence {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c, err := NewConfluence(ConfluenceConfig{ServiceConfig: svc(srv.URL + "/wiki/rest/api"), SpaceKey: "ENG"}, fastRetry(3))
	require.NoError(t, err)
	return c
}

func writeJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

// --- Jira ----------------------------------------------------------------

func TestJiraCreateTask(t *testing.T) {
	var got map[string]any
	j, srv := newJira(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/rest/api/3/issue", r.URL.Path)
		user, pass, ok := r.BasicAuth()
		assert.True(t, ok)
		assert.Equal(t, "user@company.com", user)
		assert.Equal(t, "secret-token", pass)
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		require.NoError(t, json.NewDecoder(r.Body).Decode(&got))
		writeJSON(w, 201, `{"id":"10001","key":"WP-42","self":"http://x"}`)
	})

	task, err := j.CreateTask(context.Background(), domain.ExternalTask{
		Title: "Вход\nв систему", Description: "Первый абзац.\n\nВторой абзац.",
		Metadata: map[string]string{"labels": "backend, auth", "issue_type": "Story"},
	})
	require.NoError(t, err)
	assert.Equal(t, "WP-42", task.ID)
	assert.Equal(t, srv.URL+"/browse/WP-42", task.URL)
	assert.Equal(t, "To Do", task.Status)

	fields := got["fields"].(map[string]any)
	assert.Equal(t, map[string]any{"key": "WP"}, fields["project"])
	assert.Equal(t, "Вход в систему", fields["summary"])
	assert.Equal(t, map[string]any{"name": "Story"}, fields["issuetype"])
	assert.Equal(t, []any{"backend", "auth"}, fields["labels"])
	desc := fields["description"].(map[string]any)
	assert.Equal(t, "doc", desc["type"])
	assert.Len(t, desc["content"], 2, "два абзаца ADF")
}

func TestJiraCreateTaskErrors(t *testing.T) {
	j, _ := newJira(t, func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 201, `{"id":"1"}`) })
	_, err := j.CreateTask(context.Background(), domain.ExternalTask{Title: "  "})
	require.Error(t, err)
	_, err = j.CreateTask(context.Background(), domain.ExternalTask{Title: "x"})
	require.Error(t, err, "в ответе нет ключа")

	j401, _ := newJira(t, func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 401, `{"message":"bad token"}`) })
	_, err = j401.CreateTask(context.Background(), domain.ExternalTask{Title: "x"})
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrUnauthorized)
	assert.NotContains(t, err.Error(), "secret-token")
}

func TestJiraUpdateTaskStatus(t *testing.T) {
	var posted map[string]map[string]string
	j, _ := newJira(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/rest/api/3/issue/WP-42" {
			writeJSON(w, 200, `{"key":"WP-42","fields":{"status":{"name":"To Do"}}}`)
			return
		}
		assert.Equal(t, "/rest/api/3/issue/WP-42/transitions", r.URL.Path)
		if r.Method == http.MethodGet {
			writeJSON(w, 200, `{"transitions":[{"id":"11","name":"Start","to":{"name":"In Progress"}},{"id":"31","name":"Finish","to":{"name":"Done"}}]}`)
			return
		}
		require.NoError(t, json.NewDecoder(r.Body).Decode(&posted))
		w.WriteHeader(204)
	})
	require.NoError(t, j.UpdateTaskStatus(context.Background(), "WP-42", "done"))
	assert.Equal(t, "31", posted["transition"]["id"])

	err := j.UpdateTaskStatus(context.Background(), "WP-42", "Review")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "In Progress, Done", "перечислены доступные статусы")
}

func TestJiraGetAndSearchDocuments(t *testing.T) {
	j, srv := newJira(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/api/3/issue/WP-1":
			writeJSON(w, 200, `{"key":"WP-1","fields":{"summary":"Вход","status":{"name":"In Progress"},
			  "description":{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Пользователь входит"}]},
			  {"type":"bulletList","content":[{"type":"listItem","content":[{"type":"paragraph","content":[{"type":"text","text":"по email"}]}]}]}]}}}`)
		case "/rest/api/3/issue/WP-2":
			writeJSON(w, 200, `{"key":"WP-2","fields":{"summary":"Старая","description":"текст v2","status":{"name":"Done"}}}`)
		case "/rest/api/3/issue/WP-404":
			writeJSON(w, 404, `{"errorMessages":["Issue Does Not Exist"]}`)
		case "/rest/api/3/search":
			assert.Contains(t, r.URL.Query().Get("jql"), `project = "WP"`)
			assert.Contains(t, r.URL.Query().Get("jql"), `text ~ "вход \"quoted\""`)
			writeJSON(w, 200, `{"issues":[{"key":"WP-1","fields":{"summary":"Вход","description":null,"status":{"name":"To Do"}}}]}`)
		default:
			t.Errorf("неожиданный путь %s", r.URL.Path)
		}
	})
	doc, err := j.GetDocument(context.Background(), "WP-1")
	require.NoError(t, err)
	assert.Equal(t, "WP-1: Вход", doc.Title)
	assert.Equal(t, srv.URL+"/browse/WP-1", doc.URL)
	assert.Contains(t, doc.Content, "Статус: In Progress")
	assert.Contains(t, doc.Content, "Пользователь входит")
	assert.Contains(t, doc.Content, "- по email")

	doc, err = j.GetDocument(context.Background(), "WP-2")
	require.NoError(t, err)
	assert.Contains(t, doc.Content, "текст v2", "описание API v2 — строка")

	_, err = j.GetDocument(context.Background(), "WP-404")
	assert.ErrorIs(t, err, ErrNotFound)

	docs, err := j.SearchDocuments(context.Background(), `вход "quoted"`)
	require.NoError(t, err)
	require.Len(t, docs, 1)
	assert.Equal(t, "WP-1", docs[0].ID)
}

func TestJiraConfigValidation(t *testing.T) {
	_, err := NewJira(JiraConfig{ServiceConfig: svc("http://x")}, nil)
	require.Error(t, err, "нет project_key")
	_, err = NewJira(JiraConfig{ServiceConfig: svc(""), ProjectKey: "WP"}, nil)
	require.Error(t, err, "нет url")
}

// --- Confluence ------------------------------------------------------------

const confluenceBody = `<h1>Требования</h1><p>Система <strong>должна</strong> поддерживать &laquo;вход&raquo;.</p>` +
	`<ul><li>по email</li><li>по <a href="https://example.com/sso">SSO</a></li></ul>`

func TestConfluenceGetDocumentConvertsToMarkdown(t *testing.T) {
	c := newConfluence(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/wiki/rest/api/content/12345", r.URL.Path)
		assert.Equal(t, "body.storage", r.URL.Query().Get("expand"))
		writeJSON(w, 200, `{"id":"12345","title":"Требования","body":{"storage":{"value":`+quote(confluenceBody)+`}},
		  "_links":{"base":"https://company.atlassian.net/wiki","webui":"/spaces/ENG/pages/12345"}}`)
	})
	doc, err := c.GetDocument(context.Background(), "12345")
	require.NoError(t, err)
	assert.Equal(t, "12345", doc.ID)
	assert.Equal(t, "https://company.atlassian.net/wiki/spaces/ENG/pages/12345", doc.URL)
	assert.Equal(t, "# Требования\n\nСистема **должна** поддерживать «вход».\n\n- по email\n- по [SSO](https://example.com/sso)", doc.Content)
}

func quote(s string) string { b, _ := json.Marshal(s); return string(b) }

func TestConfluenceErrors(t *testing.T) {
	for status, want := range map[int]error{401: ErrUnauthorized, 403: ErrUnauthorized, 404: ErrNotFound} {
		status, want := status, want
		c := newConfluence(t, func(w http.ResponseWriter, r *http.Request) { writeJSON(w, status, `{"message":"no"}`) })
		_, err := c.GetDocument(context.Background(), "1")
		assert.ErrorIs(t, err, want, "HTTP %d", status)
		var apiErr *APIError
		require.True(t, errors.As(err, &apiErr))
		assert.Equal(t, status, apiErr.Status)
	}
}

func TestConfluenceSearch(t *testing.T) {
	c := newConfluence(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/wiki/rest/api/content/search", r.URL.Path)
		cql := r.URL.Query().Get("cql")
		assert.Contains(t, cql, `space = "ENG"`)
		assert.Contains(t, cql, `text ~ "требования"`)
		writeJSON(w, 200, `{"results":[{"id":"1","title":"A","body":{"storage":{"value":"<p>a</p>"}},"_links":{"webui":"/x"}}]}`)
	})
	docs, err := c.SearchDocuments(context.Background(), "требования")
	require.NoError(t, err)
	require.Len(t, docs, 1)
	assert.Equal(t, "a", docs[0].Content)
	assert.True(t, strings.HasSuffix(docs[0].URL, "/x"))
}

func TestConfluenceToolsUnsupported(t *testing.T) {
	c := newConfluence(t, func(w http.ResponseWriter, r *http.Request) {})
	_, err := c.CreateTask(context.Background(), domain.ExternalTask{Title: "x"})
	assert.ErrorIs(t, err, ErrUnsupported)
	assert.ErrorIs(t, c.UpdateTaskStatus(context.Background(), "1", "Done"), ErrUnsupported)
	assert.Equal(t, "confluence", c.Name())
}

// --- Базовый клиент: повторы, таймаут, аутентификация -----------------------

func TestClientRetriesServerErrors(t *testing.T) {
	var calls int32
	c := newConfluence(t, func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&calls, 1) < 3 {
			writeJSON(w, 503, `{}`)
			return
		}
		writeJSON(w, 200, `{"id":"1","title":"t","body":{"storage":{"value":"<p>ok</p>"}}}`)
	})
	doc, err := c.GetDocument(context.Background(), "1")
	require.NoError(t, err)
	assert.Equal(t, "ok", doc.Content)
	assert.EqualValues(t, 3, atomic.LoadInt32(&calls))
}

func TestClientDoesNotRetryClientErrors(t *testing.T) {
	var calls int32
	c := newConfluence(t, func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		writeJSON(w, 400, `{}`)
	})
	_, err := c.GetDocument(context.Background(), "1")
	require.Error(t, err)
	assert.EqualValues(t, 1, atomic.LoadInt32(&calls))
}

func TestClientGivesUpAfterMaxAttempts(t *testing.T) {
	var calls int32
	c := newConfluence(t, func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		writeJSON(w, 500, `boom`)
	})
	_, err := c.GetDocument(context.Background(), "1")
	require.Error(t, err)
	assert.EqualValues(t, 3, atomic.LoadInt32(&calls))
}

func TestClientHonorsRetryAfter(t *testing.T) {
	var calls int32
	c := newConfluence(t, func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&calls, 1) == 1 {
			w.Header().Set("Retry-After", "7")
			writeJSON(w, 429, `{}`)
			return
		}
		writeJSON(w, 200, `{"id":"1","title":"t"}`)
	})
	var slept []time.Duration
	c.c.sleep = func(_ context.Context, d time.Duration) error { slept = append(slept, d); return nil }
	_, err := c.GetDocument(context.Background(), "1")
	require.NoError(t, err)
	assert.Equal(t, []time.Duration{7 * time.Second}, slept)
}

func TestClientPerAttemptTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(2 * time.Second):
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	cfg := svc(srv.URL)
	cfg.Timeout = "50ms"
	c, err := NewConfluence(ConfluenceConfig{ServiceConfig: cfg}, fastRetry(2))
	require.NoError(t, err)

	start := time.Now()
	_, err = c.GetDocument(context.Background(), "1")
	require.Error(t, err)
	assert.Less(t, time.Since(start), time.Second)
}

func TestClientContextCancelStopsRetries(t *testing.T) {
	var calls int32
	c := newConfluence(t, func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		writeJSON(w, 500, `{}`)
	})
	ctx, cancel := context.WithCancel(context.Background())
	c.c.sleep = func(ctx context.Context, d time.Duration) error { cancel(); return ctx.Err() }
	_, err := c.GetDocument(ctx, "1")
	require.Error(t, err)
	assert.EqualValues(t, 1, atomic.LoadInt32(&calls))
}

func TestBearerAuthAndBadJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer tok", r.Header.Get("Authorization"))
		writeJSON(w, 200, `{not json`)
	}))
	defer srv.Close()
	c, err := NewConfluence(ConfluenceConfig{ServiceConfig: ServiceConfig{URL: srv.URL, AuthType: "bearer", Token: "tok"}}, fastRetry(1))
	require.NoError(t, err)
	_, err = c.GetDocument(context.Background(), "1")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "разбор ответа")
}

func TestNetworkErrorIsRetriedAndReported(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL
	srv.Close() // соединение будет отвергнуто
	c, err := NewConfluence(ConfluenceConfig{ServiceConfig: svc(url)}, fastRetry(2))
	require.NoError(t, err)
	_, err = c.GetDocument(context.Background(), "1")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "secret-token")
}

// --- Конфигурация -------------------------------------------------------------

func TestLoadConfigFromYAMLWithEnv(t *testing.T) {
	t.Setenv("JIRA_TOKEN", "from-env")
	t.Setenv("JIRA_HOST", "https://company.atlassian.net")
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte(`
theme: dark
mcp:
  jira:
    enabled: true
    url: "${JIRA_HOST}/rest/api/3"
    auth_type: basic
    username: user@company.com
    token_env: JIRA_TOKEN
    project_key: WP
  confluence:
    enabled: false
    url: "https://company.atlassian.net/wiki/rest/api"
    token_env: CONFLUENCE_TOKEN
`), 0o644))

	cfg, err := LoadConfig(path)
	require.NoError(t, err)
	require.NotNil(t, cfg.Jira)
	assert.Equal(t, "WP", cfg.Jira.ProjectKey)

	r, err := cfg.Jira.resolve("jira")
	require.NoError(t, err)
	assert.Equal(t, "https://company.atlassian.net/rest/api/3", r.baseURL)
	assert.Equal(t, "from-env", r.token)

	reg, err := NewRegistryFromConfig(cfg)
	require.NoError(t, err)
	_, hasJira := reg.Client("jira")
	_, hasConf := reg.Client("confluence")
	assert.True(t, hasJira)
	assert.False(t, hasConf, "confluence выключен")
	_, ok := reg.Tools()
	assert.True(t, ok)
}

func TestLoadConfigMissingAndBroken(t *testing.T) {
	cfg, err := LoadConfig(filepath.Join(t.TempDir(), "none.yaml"))
	require.NoError(t, err)
	assert.Nil(t, cfg.Jira)

	path := filepath.Join(t.TempDir(), "c.yaml")
	require.NoError(t, os.WriteFile(path, []byte("theme: dark\n"), 0o644))
	cfg, err = LoadConfig(path)
	require.NoError(t, err)
	assert.Nil(t, cfg.Jira)

	require.NoError(t, os.WriteFile(path, []byte("mcp: [broken"), 0o644))
	_, err = LoadConfig(path)
	require.Error(t, err)

	reg, err := LoadRegistry(filepath.Join(t.TempDir(), "none.yaml"))
	require.NoError(t, err)
	assert.Nil(t, reg)
	_, ok := reg.Client("jira")
	assert.False(t, ok, "методы nil-реестра безопасны")
}

func TestResolveValidation(t *testing.T) {
	t.Setenv("EMPTY_TOKEN", "")
	t.Setenv("OK_TOKEN", "v")
	cases := map[string]ServiceConfig{
		"нет url":           {TokenEnv: "OK_TOKEN", Username: "u"},
		"не http":           {URL: "ftp://x", TokenEnv: "OK_TOKEN", Username: "u"},
		"basic без user":    {URL: "http://x", AuthType: "basic", TokenEnv: "OK_TOKEN"},
		"неизвестный auth":  {URL: "http://x", AuthType: "digest", TokenEnv: "OK_TOKEN"},
		"нет token_env":     {URL: "http://x", Username: "u"},
		"пустая переменная": {URL: "http://x", Username: "u", TokenEnv: "EMPTY_TOKEN"},
		"плохой timeout":    {URL: "http://x", Username: "u", TokenEnv: "OK_TOKEN", Timeout: "abc"},
	}
	for name, cfg := range cases {
		_, err := cfg.resolve("svc")
		assert.Error(t, err, name)
	}

	r, err := ServiceConfig{URL: "http://x/", TokenEnv: "${OK_TOKEN}", Timeout: "2s"}.resolve("svc")
	require.NoError(t, err)
	assert.Equal(t, AuthBearer, r.authType, "без username — bearer")
	assert.Equal(t, "http://x", r.baseURL)
	assert.Equal(t, 2*time.Second, r.timeout)
}

func TestRegistryFromConfigCollectsErrors(t *testing.T) {
	cfg := Config{
		Jira:       &JiraConfig{ServiceConfig: ServiceConfig{Enabled: true, URL: "http://x", Username: "u", TokenEnv: "NO_SUCH_VAR_XYZ"}, ProjectKey: "WP"},
		Confluence: &ConfluenceConfig{ServiceConfig: svc("http://x")},
	}
	cfg.Confluence.Enabled = true
	reg, err := NewRegistryFromConfig(cfg)
	require.Error(t, err, "Jira настроена неверно")
	require.NotNil(t, reg, "Confluence всё равно создан")
	_, ok := reg.Client("confluence")
	assert.True(t, ok)
	_, ok = reg.Tools()
	assert.False(t, ok)

	reg, err = NewRegistryFromConfig(Config{})
	require.NoError(t, err)
	assert.Nil(t, reg)
}

func TestRegistryFetchExternal(t *testing.T) {
	c := newConfluence(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"id":"77","title":"T","body":{"storage":{"value":"<p>тело</p>"}}}`)
	})
	reg := NewRegistry(c)

	doc, err := reg.FetchExternal(context.Background(), domain.ExternalRef{System: "confluence", ID: "77"})
	require.NoError(t, err)
	assert.Equal(t, "тело", doc.Content)

	_, err = reg.FetchExternal(context.Background(), domain.ExternalRef{System: "jira", ID: "WP-1"})
	require.Error(t, err, "система не настроена")
	_, err = reg.FetchExternal(context.Background(), domain.ExternalRef{System: "confluence", URL: "https://x/wiki/y"})
	require.Error(t, err, "нет ID")
}

func TestAPIErrorMessage(t *testing.T) {
	assert.Equal(t, "mcp: jira: HTTP 500: boom", (&APIError{System: "jira", Status: 500, Body: "boom"}).Error())
	assert.Equal(t, "mcp: jira: HTTP 500", (&APIError{System: "jira", Status: 500}).Error())
	assert.False(t, (&APIError{Status: 500}).Is(ErrNotFound))
}

// --- HTML → Markdown ------------------------------------------------------------

func TestHTMLToMarkdown(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"заголовки", "<h2>Раздел</h2><h3>Под</h3><p>Текст</p>", "## Раздел\n\n### Под\n\nТекст"},
		{"выделение и код", "<p><b>жирный</b> <i>курсив</i> <code>x := 1</code></p>", "**жирный** *курсив* `x := 1`"},
		{"нумерованный список", "<ol><li>один</li><li>два</li></ol>", "1. один\n2. два"},
		{"вложенный список", "<ul><li>a<ul><li>b</li></ul></li><li>c</li></ul>", "- a\n  - b\n- c"},
		{"pre", "<pre>line1\n  line2</pre>", "```\nline1\n  line2\n```"},
		{"макрос code", `<ac:structured-macro ac:name="code"><ac:plain-text-body><![CDATA[fmt.Println("x")]]></ac:plain-text-body></ac:structured-macro>`, "```\nfmt.Println(\"x\")\n```"},
		{"таблица", "<table><tr><th>A</th><th>B</th></tr><tr><td>1</td><td>2</td></tr></table>", "| A | B |\n| --- | --- |\n| 1 | 2 |"},
		{"сущности", "<p>a &amp; b &lt;c&gt; &nbsp;d</p>", "a & b <c> d"},
		{"br и hr", "<p>a<br/>b</p><hr/><p>c</p>", "a\nb\n\n---\n\nc"},
		{"script и комментарии", "<p>a</p><script>alert(1)</script><!-- c --><style>p{}</style><p>b</p>", "a\n\nb"},
		{"ссылка без href", "<a>текст</a>", "текст"},
		{"неизвестные теги", "<span class='x'>до</span> <ac:link>после</ac:link>", "до после"},
		{"незакрытый тег", "<p>a < b", "a < b"},
		{"пусто", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, HTMLToMarkdown(tc.in))
		})
	}
}

func TestJiraUpdateTaskStatusIsIdempotent(t *testing.T) {
	var posts int32
	j, _ := newJira(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			atomic.AddInt32(&posts, 1)
		}
		writeJSON(w, 200, `{"key":"WP-1","fields":{"status":{"name":"Done"}},"transitions":[]}`)
	})
	require.NoError(t, j.UpdateTaskStatus(context.Background(), "WP-1", "done"))
	assert.Zero(t, atomic.LoadInt32(&posts), "уже в нужном статусе — переход не выполняется")
}

func TestJiraPushStatusUsesStatusMap(t *testing.T) {
	var posted map[string]map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/transitions"):
			writeJSON(w, 200, `{"transitions":[{"id":"5","name":"Закрыть","to":{"name":"Готово"}}]}`)
		case r.Method == http.MethodGet:
			writeJSON(w, 200, `{"key":"WP-1","fields":{"status":{"name":"В работе"}}}`)
		default:
			require.NoError(t, json.NewDecoder(r.Body).Decode(&posted))
			w.WriteHeader(204)
		}
	}))
	defer srv.Close()
	j, err := NewJira(JiraConfig{ServiceConfig: svc(srv.URL + "/rest/api/3"), ProjectKey: "WP",
		StatusMap: map[string]string{"DONE": "Готово", "in_progress": "В работе"}}, fastRetry(1))
	require.NoError(t, err)

	require.NoError(t, j.PushStatus(context.Background(), "WP-1", "done"))
	assert.Equal(t, "5", posted["transition"]["id"])
	require.NoError(t, j.PushStatus(context.Background(), "WP-1", "in_progress"), "уже в этом статусе")
	assert.Error(t, j.PushStatus(context.Background(), "WP-1", "weird"))
}

func TestFileLoggerAppendsLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "logs", "mcp.log")
	logf := FileLogger(path)
	logf("первая")
	logf("вторая")
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	require.Len(t, lines, 2)
	assert.True(t, strings.HasSuffix(lines[1], " вторая"))
}

func TestRegistryJira(t *testing.T) {
	j, _ := newJira(t, func(w http.ResponseWriter, r *http.Request) {})
	got, ok := NewRegistry(j).Jira()
	assert.True(t, ok)
	assert.Same(t, j, got)
	_, ok = NewRegistry().Jira()
	assert.False(t, ok)
}
