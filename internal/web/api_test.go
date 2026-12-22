// Integration-тесты REST API веб-миграции: этапы, таск-трекер, сборка,
// аутентификация, rate limiting, cookie-сессии и SSE-события. Все
// зависимости — in-memory фейки (структурно удовлетворяют интерфейсам app).
package web

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mvtataurov-tech/workplace/internal/app"
	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/shell"
)

// --- Фейки -------------------------------------------------------------------

// apiFakeArtifactStore — хранилище артефактов для StageManager.
type apiFakeArtifactStore struct {
	mu        sync.Mutex
	artifacts map[string]*domain.Artifact
}

func (f *apiFakeArtifactStore) add(a *domain.Artifact) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.artifacts == nil {
		f.artifacts = map[string]*domain.Artifact{}
	}
	f.artifacts[a.ID] = a
}

func (f *apiFakeArtifactStore) UpdateStatus(id string, status domain.Status) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	a, ok := f.artifacts[id]
	if !ok {
		return domain.ErrNotFound
	}
	a.Status = status
	return nil
}

func (f *apiFakeArtifactStore) ListByStage(stage domain.Stage) ([]*domain.Artifact, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*domain.Artifact
	for _, a := range f.artifacts {
		st, err := domain.StageForType(a.Type)
		if err == nil && st == stage {
			out = append(out, a)
		}
	}
	return out, nil
}

// apiFakeGit — git-коммитер для StageManager.
type apiFakeGit struct {
	mu      sync.Mutex
	commits []string
}

func (f *apiFakeGit) Commit(message string, _ []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.commits = append(f.commits, message)
	return nil
}

// apiFakeTaskStore — хранилище задач для TaskService.
type apiFakeTaskStore struct {
	mu       sync.Mutex
	features map[string]*domain.Feature
	stories  map[string]*domain.Story
}

func (f *apiFakeTaskStore) SaveFeature(ft *domain.Feature) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.features == nil {
		f.features = map[string]*domain.Feature{}
	}
	cp := *ft
	f.features[ft.ID] = &cp
	return nil
}

func (f *apiFakeTaskStore) LoadFeature(id string) (*domain.Feature, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ft, ok := f.features[id]
	if !ok {
		return nil, domain.ErrNotFound
	}
	cp := *ft
	return &cp, nil
}

func (f *apiFakeTaskStore) ListFeatures() ([]*domain.Feature, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*domain.Feature
	for _, ft := range f.features {
		cp := *ft
		out = append(out, &cp)
	}
	return out, nil
}

func (f *apiFakeTaskStore) SaveStory(st *domain.Story) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stories == nil {
		f.stories = map[string]*domain.Story{}
	}
	cp := *st
	f.stories[st.ID] = &cp
	return nil
}

func (f *apiFakeTaskStore) LoadStory(id string) (*domain.Story, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st, ok := f.stories[id]
	if !ok {
		return nil, domain.ErrNotFound
	}
	cp := *st
	return &cp, nil
}

func (f *apiFakeTaskStore) ListStories() ([]*domain.Story, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*domain.Story
	for _, st := range f.stories {
		cp := *st
		out = append(out, &cp)
	}
	return out, nil
}

// apiFakeTaskGit — git для TaskService (состояния PR по веткам).
type apiFakeTaskGit struct {
	mu       sync.Mutex
	prStates map[string]string
	branches []string
}

func (f *apiFakeTaskGit) CreateBranch(name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.branches = append(f.branches, name)
	return nil
}

func (f *apiFakeTaskGit) Checkout(string) error { return nil }

func (f *apiFakeTaskGit) GetCurrentBranch() (string, error) { return "main", nil }

func (f *apiFakeTaskGit) PullRequestState(branch string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.prStates[branch], nil
}

// apiFakeShell — раннер сборки: режим «echo» выдаёт строки и завершается,
// режим «block» ждёт отмены контекста.
type apiFakeShell struct {
	mode  string // "echo" | "block"
	lines []string
	ctxCh chan context.Context // сюда кладётся контекст StreamEx (буфер 1)
}

func (f *apiFakeShell) Run(_ context.Context, _, _ string) (*shell.ShellResult, error) {
	return &shell.ShellResult{}, nil
}

func (f *apiFakeShell) Stream(ctx context.Context, cmd, dir string) (<-chan string, <-chan string, error) {
	_, so, _, err := f.StreamEx(ctx, cmd, dir)
	go func() { _, _ = <-so }()
	return nil, so, err
}

func (f *apiFakeShell) StreamEx(ctx context.Context, _, _ string) (<-chan string, <-chan string, <-chan error, error) {
	stdout := make(chan string)
	stderr := make(chan string)
	done := make(chan error, 1)
	if f.ctxCh != nil {
		select {
		case f.ctxCh <- ctx:
		default:
		}
	}
	go func() {
		switch f.mode {
		case "block":
			<-ctx.Done()
			close(stdout)
			close(stderr)
			done <- ctx.Err()
		default: // echo
			for _, l := range f.lines {
				select {
				case stdout <- l:
				case <-ctx.Done():
					close(stdout)
					close(stderr)
					done <- ctx.Err()
					return
				}
			}
			close(stdout)
			close(stderr)
			done <- nil
		}
	}()
	return stdout, stderr, done, nil
}

// apiFailingValidator — ИИ-валидатор этапов, всегда «не пройден».
type apiFailingValidator struct{}

func (apiFailingValidator) ValidateStage(_ context.Context, _ domain.Stage, _, _ string) (*domain.StageValidationResult, error) {
	return &domain.StageValidationResult{StagePassed: false}, nil
}

// --- Хелпер сервера -----------------------------------------------------------

const apiTestToken = "abcdef0123456789" // валидный X-Session-Token (hex ≥ 8)

func newAPITestServer(t *testing.T, opts Options) *httptest.Server {
	t.Helper()
	if opts.ConfigPath == "" {
		opts.ConfigPath = filepath.Join(t.TempDir(), "llm.json")
	}
	if opts.NewProvider == nil {
		opts.NewProvider = func(llm.Config) llm.LLMProvider { return nil }
	}
	if opts.WebConfig == nil {
		wc := DefaultWebConfig()
		wc.RateLimit = 100_000 // не мешаем тестам
		opts.WebConfig = &wc
	}
	srv, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return httptest.NewServer(srv)
}

func apiDo(t *testing.T, ts *httptest.Server, method, path string, body any, headers map[string]string) (*http.Response, []byte) {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		rdr = strings.NewReader(string(data))
	}
	req, err := http.NewRequest(method, ts.URL+path, rdr)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	data := make([]byte, 0, 4096)
	buf := make([]byte, 4096)
	for {
		n, err := resp.Body.Read(buf)
		data = append(data, buf[:n]...)
		if err != nil {
			break
		}
	}
	return resp, data
}

func apiToken() map[string]string { return map[string]string{"X-Session-Token": apiTestToken} }

// --- Тесты этапов ---------------------------------------------------------------

func TestStagesAPIListAndApprove(t *testing.T) {
	store := &apiFakeArtifactStore{}
	store.add(&domain.Artifact{ID: "epic_001", Title: "Эпик", Type: domain.Epic, Content: "# Эпик"})
	g := &apiFakeGit{}
	ts := newAPITestServer(t, Options{Stages: app.NewStageManager(store, g)})
	defer ts.Close()

	resp, data := apiDo(t, ts, "GET", "/api/stages", nil, apiToken())
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", resp.StatusCode, data)
	}
	var list struct {
		Current string     `json:"current"`
		Stages  []stageDTO `json:"stages"`
	}
	if err := json.Unmarshal(data, &list); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if list.Current != string(domain.StageEpic) || len(list.Stages) != len(domain.AllStages) {
		t.Fatalf("список этапов: %+v", list)
	}

	// Утверждение эпика.
	resp, data = apiDo(t, ts, "POST", "/api/stages/epic/approve", map[string]any{}, apiToken())
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("approve: status %d: %s", resp.StatusCode, data)
	}

	resp, data = apiDo(t, ts, "GET", "/api/stages", nil, apiToken())
	if err := json.Unmarshal(data, &list); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if list.Current != string(domain.StageRequirements) {
		t.Fatalf("после утверждения current = %q", list.Current)
	}
	for _, st := range list.Stages {
		if st.ID == "epic" && st.Status != "approved" {
			t.Fatalf("статус epic: %+v", list.Stages)
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.commits) == 0 || g.commits[0] != "Approve epic" {
		t.Fatalf("git-коммиты: %v", g.commits)
	}
}

func TestStagesAPIUnknownStage(t *testing.T) {
	ts := newAPITestServer(t, Options{})
	defer ts.Close()

	resp, _ := apiDo(t, ts, "POST", "/api/stages/nope/approve", map[string]any{}, apiToken())
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status %d, want 404", resp.StatusCode)
	}
}

func TestStagesAPIValidationFailed(t *testing.T) {
	store := &apiFakeArtifactStore{}
	store.add(&domain.Artifact{ID: "epic_001", Title: "Эпик", Type: domain.Epic, Content: "# Эпик"})
	sm := app.NewStageManager(store, &apiFakeGit{})
	sm.SetStageValidator(apiFailingValidator{})
	ts := newAPITestServer(t, Options{Stages: sm})
	defer ts.Close()

	resp, data := apiDo(t, ts, "POST", "/api/stages/epic/approve", map[string]any{}, apiToken())
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("status %d, want 422: %s", resp.StatusCode, data)
	}

	// Этап не продвинулся.
	resp, data = apiDo(t, ts, "GET", "/api/stages", nil, apiToken())
	if err := json.Unmarshal(data, &struct {
		Current string `json:"current"`
	}{}); err != nil {
		_ = err
	}
	var list struct {
		Current string `json:"current"`
	}
	_ = json.Unmarshal(data, &list)
	if list.Current != string(domain.StageEpic) {
		t.Fatalf("этап должен остаться epic: %q", list.Current)
	}
}

// --- Тесты таск-трекера ----------------------------------------------------------

func TestTasksAPI(t *testing.T) {
	taskStore := &apiFakeTaskStore{}
	taskGit := &apiFakeTaskGit{prStates: map[string]string{}}
	tsvc := app.NewTaskService(taskStore, taskGit)
	if err := tsvc.CreateFeature(&domain.Feature{ID: "feature_auth", Title: "Авторизация"}); err != nil {
		t.Fatalf("create feature: %v", err)
	}
	ts := newAPITestServer(t, Options{Tasks: tsvc})
	defer ts.Close()

	// Дерево.
	resp, data := apiDo(t, ts, "GET", "/api/tasks/tree", nil, apiToken())
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(data), "feature_auth") {
		t.Fatalf("tree: status %d: %s", resp.StatusCode, data)
	}

	// Создание истории (ветка feature/story_login).
	resp, data = apiDo(t, ts, "POST", "/api/tasks/story", map[string]any{
		"id": "story_login", "parent_id": "feature_auth", "title": "Вход",
	}, apiToken())
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("story: status %d: %s", resp.StatusCode, data)
	}
	taskGit.mu.Lock()
	branches := append([]string(nil), taskGit.branches...)
	taskGit.mu.Unlock()
	if len(branches) == 0 || branches[0] != "feature/story_login" {
		t.Fatalf("ветки: %v", branches)
	}

	// Дубликат — ошибка.
	resp, _ = apiDo(t, ts, "POST", "/api/tasks/story", map[string]any{
		"id": "story_login", "parent_id": "feature_auth", "title": "Вход",
	}, apiToken())
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("дубликат: status %d, want 400", resp.StatusCode)
	}

	// Синхронизация: PR смёржен → done.
	taskGit.mu.Lock()
	taskGit.prStates["feature/story_login"] = "MERGED"
	taskGit.mu.Unlock()
	resp, data = apiDo(t, ts, "POST", "/api/tasks/sync", map[string]any{}, apiToken())
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(data), "story_login") {
		t.Fatalf("sync: status %d: %s", resp.StatusCode, data)
	}
	st, err := taskStore.LoadStory("story_login")
	if err != nil {
		t.Fatalf("load story: %v", err)
	}
	if st.Status != domain.TaskDone {
		t.Fatalf("статус истории: %q", st.Status)
	}
}

func TestTasksAPINotConfigured(t *testing.T) {
	ts := newAPITestServer(t, Options{})
	defer ts.Close()

	resp, _ := apiDo(t, ts, "GET", "/api/tasks/tree", nil, apiToken())
	if resp.StatusCode != http.StatusNotImplemented {
		t.Fatalf("status %d, want 501", resp.StatusCode)
	}
}

// --- Тесты сборки ------------------------------------------------------------------

func TestBuildAPIEcho(t *testing.T) {
	runner := &apiFakeShell{mode: "echo", lines: []string{"out1", "out2"}}
	sessions := app.NewSessionManager(app.SessionOptions{})
	ts := newAPITestServer(t, Options{Shell: runner, Sessions: sessions})
	defer ts.Close()

	resp, data := apiDo(t, ts, "POST", "/api/build/start", map[string]any{"command": "make build"}, apiToken())
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("start: status %d: %s", resp.StatusCode, data)
	}
	var info struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(data, &info)
	if info.ID == "" {
		t.Fatal("пустой ID операции")
	}

	// Сборка завершается — статус становится не-running с last.status=done.
	var st BuildStatus
	deadline := time.Now().Add(2 * time.Second)
	for {
		_, data = apiDo(t, ts, "GET", "/api/build/status", nil, apiToken())
		_ = json.Unmarshal(data, &st)
		if !st.Running || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if st.Running {
		t.Fatal("сборка не завершилась")
	}
	if st.Last == nil || st.Last.Status != app.BuildDone {
		t.Fatalf("итог: %+v", st.Last)
	}

	// Статус сборки виден в сессии.
	sess, _ := sessions.Snapshot(apiTestToken)
	if sess.Build.Status != app.BuildDone || sess.Build.OpID != info.ID {
		t.Fatalf("состояние сборки в сессии: %+v", sess.Build)
	}

	// Повторный запуск — новая операция.
	resp, _ = apiDo(t, ts, "POST", "/api/build/start", map[string]any{"command": "make test"}, apiToken())
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("второй start: status %d", resp.StatusCode)
	}
}

func TestBuildAPICancel(t *testing.T) {
	runner := &apiFakeShell{mode: "block", ctxCh: make(chan context.Context, 1)}
	ts := newAPITestServer(t, Options{Shell: runner})
	defer ts.Close()

	resp, data := apiDo(t, ts, "POST", "/api/build/start", map[string]any{"command": "sleep 60"}, apiToken())
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("start: status %d: %s", resp.StatusCode, data)
	}
	var info struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(data, &info)

	// Ждём, пока StreamEx получит контекст (гарантия, что процесс «запущен»).
	select {
	case <-runner.ctxCh:
	case <-time.After(2 * time.Second):
		t.Fatal("StreamEx не вызван")
	}

	// Отмена.
	resp, _ = apiDo(t, ts, "POST", "/api/build/cancel", map[string]any{"id": info.ID}, apiToken())
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("cancel: status %d", resp.StatusCode)
	}

	var st BuildStatus
	deadline := time.Now().Add(2 * time.Second)
	for {
		_, data = apiDo(t, ts, "GET", "/api/build/status", nil, apiToken())
		_ = json.Unmarshal(data, &st)
		if !st.Running || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if st.Last == nil || st.Last.Status != app.BuildCancelled {
		t.Fatalf("итог отмены: %+v", st.Last)
	}

	// Отмена несуществующей операции — 404.
	resp, _ = apiDo(t, ts, "POST", "/api/build/cancel", map[string]any{"id": "ffffffffffffffff"}, apiToken())
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("cancel чужой операции: status %d, want 404", resp.StatusCode)
	}
}

// --- Аутентификация и rate limit ----------------------------------------------------

func TestWebAuthAPIKey(t *testing.T) {
	wc := DefaultWebConfig()
	wc.Auth = WebAuthConfig{Enabled: true, Type: AuthAPIKey, APIKey: "sk-test-12345678"}
	ts := newAPITestServer(t, Options{WebConfig: &wc})
	defer ts.Close()

	// Без ключа — 401.
	resp, _ := apiDo(t, ts, "GET", "/api/session", nil, apiToken())
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status %d, want 401", resp.StatusCode)
	}
	// X-API-Key.
	resp, _ = apiDo(t, ts, "GET", "/api/session", nil, map[string]string{
		"X-Session-Token": apiTestToken, "X-API-Key": "sk-test-12345678",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("X-API-Key: status %d", resp.StatusCode)
	}
	// Bearer.
	resp, _ = apiDo(t, ts, "GET", "/api/session", nil, map[string]string{
		"X-Session-Token": apiTestToken, "Authorization": "Bearer sk-test-12345678",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Bearer: status %d", resp.StatusCode)
	}
	// Неверный ключ — 401.
	resp, _ = apiDo(t, ts, "GET", "/api/session", nil, map[string]string{
		"X-Session-Token": apiTestToken, "X-API-Key": "sk-wrong",
	})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("неверный ключ: status %d", resp.StatusCode)
	}
	// /healthz без аутентификации.
	resp, _ = apiDo(t, ts, "GET", "/healthz", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("healthz: status %d", resp.StatusCode)
	}
}

func TestWebAuthBasic(t *testing.T) {
	wc := DefaultWebConfig()
	wc.Auth = WebAuthConfig{Enabled: true, Type: AuthBasic, Username: "admin", Password: "s3cret-pass"}
	ts := newAPITestServer(t, Options{WebConfig: &wc})
	defer ts.Close()

	req, _ := http.NewRequest("GET", ts.URL+"/api/session", nil)
	req.Header.Set("X-Session-Token", apiTestToken)
	req.SetBasicAuth("admin", "s3cret-pass")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("basic auth: status %d", resp.StatusCode)
	}

	req, _ = http.NewRequest("GET", ts.URL+"/api/session", nil)
	req.Header.Set("X-Session-Token", apiTestToken)
	req.SetBasicAuth("admin", "wrong")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("неверный пароль: status %d", resp.StatusCode)
	}
}

func TestMaskSecret(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", ""},
		{"abc", "****"},
		{"abcd", "****"},
		{"sk-1234567890", "******7890"},
	}
	for _, c := range cases {
		if got := MaskSecret(c.in); got != c.want {
			t.Fatalf("MaskSecret(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestRateLimitPerSession(t *testing.T) {
	wc := DefaultWebConfig()
	wc.RateLimit = 3
	ts := newAPITestServer(t, Options{WebConfig: &wc})
	defer ts.Close()

	for i := 0; i < 3; i++ {
		resp, _ := apiDo(t, ts, "GET", "/api/stages", nil, apiToken())
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("запрос %d: status %d", i+1, resp.StatusCode)
		}
	}
	resp, _ := apiDo(t, ts, "GET", "/api/stages", nil, apiToken())
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("4-й запрос: status %d, want 429", resp.StatusCode)
	}

	// Другая сессия — свой лимит.
	resp, _ = apiDo(t, ts, "GET", "/api/stages", nil, map[string]string{"X-Session-Token": "1234567890abcdef"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("другая сессия: status %d", resp.StatusCode)
	}
}

// --- Сессии и события -----------------------------------------------------------------

func TestSessionCookieAndApproveFallback(t *testing.T) {
	ts := newAPITestServer(t, Options{}) // без StageManager — session-fallback
	defer ts.Close()

	jar := &http.CookieJar{}
	_ = jar // cookie проверяем вручную через заголовок Set-Cookie

	// Первый запрос создаёт сессию и выдаёт cookie.
	resp, data := apiDo(t, ts, "GET", "/api/session", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("session: status %d", resp.StatusCode)
	}
	cookies := resp.Cookies()
	var sid string
	found := false
	for _, c := range cookies {
		if c.Name == sessionCookieName && validSessionID(c.Value) {
			sid = c.Value
			found = true
		}
	}
	if !found {
		t.Fatalf("cookie %q не выдана: %v", sessionCookieName, cookies)
	}
	var snap struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(data, &snap)
	if snap.ID != sid {
		t.Fatalf("ID сессии в ответе %q ≠ cookie %q", snap.ID, sid)
	}

	// Утверждение этапа той же сессией (по cookie).
	req, _ := http.NewRequest("POST", ts.URL+"/api/stages/epic/approve", strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sid})
	resp2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("approve: status %d", resp2.StatusCode)
	}

	// Снапшот — этап продвинулся.
	req, _ = http.NewRequest("GET", ts.URL+"/api/session", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sid})
	resp3, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp3.Body.Close()
	var snap2 struct {
		CurrentStage string `json:"current_stage"`
	}
	_ = json.NewDecoder(resp3.Body).Decode(&snap2)
	if snap2.CurrentStage != string(domain.StageRequirements) {
		t.Fatalf("этап после утверждения: %q", snap2.CurrentStage)
	}
}

func TestEventsStreamReceivesStageChanged(t *testing.T) {
	ts := newAPITestServer(t, Options{})
	defer ts.Close()

	// Подписчик на /api/events.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", ts.URL+"/api/events", nil)
	req.Header.Set("X-Session-Token", apiTestToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("events: %v", err)
	}
	defer resp.Body.Close()

	// Утверждение этапа — событие должно прийти в поток.
	go func() {
		time.Sleep(100 * time.Millisecond)
		_, _ = apiDo(t, ts, "POST", "/api/stages/epic/approve", map[string]any{}, apiToken())
	}()

	sc := bufio.NewScanner(resp.Body)
	found := false
	for sc.Scan() {
		if strings.Contains(sc.Text(), "stage_changed") {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("событие stage_changed не получено")
	}
}
