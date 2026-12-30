// Package web — веб-интерфейс workplace: HTTP-сервер с чатом (стриминг
// ответов LLM по SSE), редактором настроек, REST API этапов и таск-трекера,
// управлением проектами (CRUD + переключение активного), стримингом сборки,
// push-событиями, CI-генерацией, WebSocket-обновлениями задач, AI-агентом
// (REST + SSE-стрим событий) и двухэтапной генерацией кода со staging-зоной
// и панелью Review (Monaco Editor). Интерфейс — статические файлы,
// встроенные в бинарник; зависимостей от TUI-пакета нет.
package web

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mvtataurov-tech/workplace/internal/app"
	"github.com/mvtataurov-tech/workplace/internal/app/agent"
	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/shell"
	"github.com/mvtataurov-tech/workplace/internal/updater"
)

//go:embed static
var staticFiles embed.FS

// maxBodyBytes — максимальный размер тела запроса.
const maxBodyBytes = 1 << 20

// monacoCSPHost — хост CDN, с которого загружается Monaco Editor
// (loader, editor.main.css/js, worker) в панели Review.
const monacoCSPHost = "https://cdn.jsdelivr.net"

// ProviderFactory создаёт LLM-провайдер по настройкам. Используется при
// старте и при каждом сохранении настроек; в тестах подменяется моком.
type ProviderFactory func(llm.Config) llm.LLMProvider

// Options — параметры сервера.
type Options struct {
	// ConfigPath — JSON-файл настроек LLM (редактируется через интерфейс).
	ConfigPath string
	// HistoryPath — файл, в котором история чата переживает перезапуск
	// (пусто — история только в памяти).
	HistoryPath string
	// NewProvider — фабрика провайдера; по умолчанию llm.NewLLMClient.
	NewProvider ProviderFactory
	// Project — общие компоненты LLM: кэш ответов, журнал, config.yaml.
	// nil — клиент без кэша и журнала.
	Project *llm.Project
	// AllowAnyHost отключает проверку заголовка Host (нужна при публикации
	// не на loopback). По умолчанию принимаются только localhost-адреса.
	AllowAnyHost bool

	// --- Веб-миграция: сессии, этапы, задачи, сборка, CI -----------------

	// Sessions — менеджер сессий; nil — создаётся в памяти (TTL из WebConfig).
	Sessions *app.SessionManager
	// Stages — Stage Manager этапов; nil — состояние этапов ведётся в сессии.
	Stages *app.StageManager
	// Tasks — сервис таск-трекера; nil — эндпоинты задач отвечают 501.
	Tasks *app.TaskService
	// Projects — менеджер проектов (CRUD + переключение активного); nil —
	// эндпоинты проектов отвечают 501.
	Projects *app.ProjectManager
	// Shell — раннер команд сборки (стриминг); nil — сборка отключена.
	Shell shell.ErrorShellRunner
	// CI — генератор GitHub Actions workflow; nil — /api/ci/generate → 501.
	CI *app.CICDGenerator
	// WebConfig — конфигурация веб-сервера; nil — дефолты + env override.
	WebConfig *WebConfig

	// --- AI-агент (AGENT-UI-03) -------------------------------------------

	// Agent — сервис сессий агента: REST /api/agent/* и SSE-стрим событий.
	// nil — маршруты агента не регистрируются.
	Agent *AgentService

	// Updater — автообновление бинарника: /api/v1/updater/check|apply.
	// nil — эндпоинты отвечают 501.
	Updater *updater.Updater

	// Workspace — менеджер воркспейсов: переключение контекста приложения
	// на лету (POST /api/v1/workspace/switch). Маршруты /api/v1/workspace/*
	// регистрируются всегда (без менеджера обработчики отвечают 501);
	// при заданном менеджере сборки и сессии агента производят контексты
	// от его поколения фоновых задач (переключение проекта отменяет
	// активные стримы), а слушатель OnSwitch перепривязывает агента/сборку
	// и инвалидирует кэш дерева задач.
	Workspace *app.WorkspaceManager

	// --- Двухэтапная генерация кода (панель Review) -------------------------

	// CodeGen — генератор кода: GenerateAndStage пишет файлы в staging-зону
	// (.workplace/staging/), CommitPending применяет утверждённые и коммитит.
	// Панель Review (Monaco) работает поверх /api/code/*. nil — эндпоинты
	// /api/code/* отвечают 501, команда чата /generate — ошибкой подключения.
	CodeGen *app.CodeGenerator
}

// Server — HTTP-обработчик веб-интерфейса.
type Server struct {
	opts Options
	mux  *http.ServeMux

	routes map[string]map[string]http.HandlerFunc // путь → метод → обработчик

	mu         sync.Mutex // защищает поля ниже
	cfg        llm.Config // действующие настройки (файл + окружение)
	provider   llm.LLMProvider
	history    []llm.Message
	busy       bool               // идёт стриминг (одновременно — один)
	chatCancel context.CancelFunc // отмена активного ответа LLM

	// --- Веб-миграция ------------------------------------------------------
	sessions  *app.SessionManager
	stages    *app.StageManager
	tasks     *app.TaskService
	projects  *app.ProjectManager
	taskCache *treeCache // кэш дерева задач (инвалидация при изменениях)
	build     *BuildService
	ci        *app.CICDGenerator
	agents    *AgentService         // сервис сессий AI-агента (nil — выключен)
	code      *app.CodeGenerator    // генератор кода со staging-зоной (nil — выключен)
	updater   *updater.Updater      // автообновление бинарника (nil — выключено)
	workspace *app.WorkspaceManager // менеджер воркспейсов (nil — выключен)
	hub       *Hub
	webCfg    WebConfig
	limiter   *rateLimiter
}

// New создаёт сервер: читает настройки (отсутствие файла — не ошибка).
func New(opts Options) (*Server, error) {
	if opts.NewProvider == nil {
		project := opts.Project
		opts.NewProvider = func(c llm.Config) llm.LLMProvider {
			if project == nil {
				return llm.NewLLMClient(c)
			}
			client, _ := project.NewClient(c) // ошибка config.yaml не мешает работе
			return client
		}
	}
	cfg, err := llm.LoadConfigOptional(opts.ConfigPath)
	if err != nil {
		return nil, err
	}

	webCfg := DefaultWebConfig()
	if opts.WebConfig != nil {
		webCfg = *opts.WebConfig
	}
	if webCfg.Auth.Type == "" {
		webCfg.Auth.Type = AuthAPIKey
	}

	sessions := opts.Sessions
	if sessions == nil {
		sessions = app.NewSessionManager(app.SessionOptions{TTL: webCfg.SessionTimeout})
	}

	s := &Server{
		opts: opts, mux: http.NewServeMux(), cfg: cfg, provider: opts.NewProvider(cfg),
		history:  loadHistory(opts.HistoryPath),
		sessions: sessions, stages: opts.Stages, tasks: opts.Tasks, projects: opts.Projects, ci: opts.CI,
		taskCache: newTreeCache(),
		webCfg:    webCfg,
		limiter:   newRateLimiter(webCfg.RateLimit, time.Minute),
	}
	s.hub = NewHub()
	s.build = NewBuildService(opts.Shell, s.hub, sessions)

	static, err := fs.Sub(staticFiles, "static")
	if err != nil {
		return nil, err
	}
	s.mux.Handle("/", http.FileServer(http.FS(static)))
	s.route("GET", "/healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})

	// Чат и состояние.
	s.route("GET", "/api/state", s.handleState)
	s.route("POST", "/api/chat", s.handleChat)
	s.route("POST", "/api/chat/clear", s.handleClear)
	s.route("POST", "/api/chat/cancel", s.handleChatCancel)
	s.route("GET", "/api/cache/stats", s.handleCacheStats)
	s.route("POST", "/api/cache/clear", s.handleCacheClear)
	s.route("GET", "/api/settings", s.handleGetSettings)
	s.route("PUT", "/api/settings", s.handlePutSettings)
	s.route("POST", "/api/settings/test", s.handleTestSettings)
	s.route("POST", "/api/models", s.handleModels)

	// Сессии и push-события.
	s.route("GET", "/api/session", s.handleSessionState)
	s.route("GET", "/api/events", s.handleEvents)

	// Этапы: точный путь (список) + префикс /api/stages/ (утверждение).
	s.route("GET", "/api/stages", s.handleStagesList)
	s.mux.HandleFunc("/api/stages/", s.handleStagesPrefix)

	// Таск-трекер: точные пути + префикс /api/tasks/ (<id>/status, webhook;
	// точные пути зарегистрированы выше и имеют приоритет в ServeMux).
	s.route("GET", "/api/tasks/tree", s.handleTasksTree)
	s.route("POST", "/api/tasks/sync", s.handleTasksSync)
	s.route("POST", "/api/tasks/story", s.handleTasksStory)
	s.route("POST", "/api/tasks/feature", s.handleTasksFeature)
	s.mux.HandleFunc("/api/tasks/", s.handleTasksPrefix)

	// WebSocket real-time обновлений задач (snapshot + батчи событий).
	s.mux.HandleFunc("/ws/tasks", s.handleTasksWS)

	// Проекты: CRUD + переключение активного проекта.
	s.registerProjectRoutes()

	// Сборка.
	s.route("POST", "/api/build/start", s.handleBuildStart)
	s.route("POST", "/api/build/cancel", s.handleBuildCancel)
	s.route("GET", "/api/build/status", s.handleBuildStatus)
	s.route("GET", "/api/build/stream", s.handleBuildStream)

	// CI/CD.
	s.route("POST", "/api/ci/generate", s.handleCIGenerate)

	// Генерация кода: staging → панель Review (Monaco) → коммит.
	s.code = opts.CodeGen
	s.registerCodeRoutes()

	// Автообновление бинарника.
	s.updater = opts.Updater
	s.registerUpdaterRoutes()

	// AI-агент (AGENT-UI-03): REST + SSE, если сервис задан.
	if opts.Agent != nil {
		s.agents = opts.Agent
		s.registerAgentRoutes()
	}

	// Воркспейсы: переключение контекста на лету. Контексты сборок и сессий
	// агента производные от поколения фоновых задач менеджера; слушатель
	// OnSwitch перепривязывает сервисы и рассылает SSE-событие.
	s.workspace = opts.Workspace
	if s.workspace != nil {
		s.build.SetWorkspace(s.workspace)
		if s.agents != nil {
			s.agents.SetWorkspace(s.workspace)
		}
		s.workspace.OnSwitch(func(oldDir, newDir string) {
			s.build.SetWorkDir(newDir)
			s.taskCache.Invalidate()
			if s.agents != nil {
				s.agents.RebindDir(newDir)
				s.agents.SetGitManager(s.workspace.Git())
				// Сессии уже отменены сменой поколения контекста; CancelAllRunning
				// подстрахует сессию, стартовавшую между отменой и перепривязкой.
				s.agents.CancelAllRunning()
			}
			s.hub.Publish(Event{Type: "workspace_switched", Data: map[string]any{
				"old_dir": oldDir, "dir": newDir,
			}})
		})
	}
	// Маршруты регистрируются всегда: без менеджера обработчики отвечают
	// 501 «воркспейсы не настроены» (иначе UI получал бы 404 от mux).
	s.registerWorkspaceRoutes()
	return s, nil
}

// AgentProvider — действующий провайдер LLM в роли провайдера агента
// (nil, если он не поддерживает вызов инструментов).
func (s *Server) AgentProvider() agent.LLMProvider {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, _ := s.provider.(agent.LLMProvider)
	return p
}

// effectiveLocked — настройки, которые реально использует клиент: файл и
// окружение плюс секция llm из .workplace/config.yaml. Вызывать под s.mu.
func (s *Server) effectiveLocked() llm.Config {
	if s.opts.Project == nil || s.opts.Project.ConfigPath == "" {
		return s.cfg
	}
	eff, _ := llm.ApplyProjectConfig(s.cfg, s.opts.Project.ConfigPath)
	return eff
}

// projectOverridesLocked — поля, которые перекрыты config.yaml и потому
// не редактируются в окне настроек. Вызывать под s.mu.
func (s *Server) projectOverridesLocked() []string {
	eff := s.effectiveLocked()
	var locked []string
	if eff.Model != s.cfg.Model {
		locked = append(locked, "model")
	}
	return locked
}

// route регистрирует обработчик для метода и пути (несколько методов на один
// путь допустимы). Шаблоны вида «GET /path» не используем: go.mod объявляет
// go 1.21, где они не работают.
func (s *Server) route(method, path string, h http.HandlerFunc) {
	if s.routes == nil {
		s.routes = map[string]map[string]http.HandlerFunc{}
	}
	if s.routes[path] == nil {
		s.routes[path] = map[string]http.HandlerFunc{}
		s.mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			handlers := s.routes[path]
			if h, ok := handlers[r.Method]; ok {
				h(w, r)
				return
			}
			allow := make([]string, 0, len(handlers))
			for m := range handlers {
				allow = append(allow, m)
			}
			sort.Strings(allow)
			w.Header().Set("Allow", strings.Join(allow, ", "))
			writeError(w, http.StatusMethodNotAllowed, "метод не поддерживается")
		})
	}
	s.routes[path][method] = h
}

// ServeHTTP реализует http.Handler: защитные проверки, аутентификация,
// сессии, rate limiting и маршрутизация.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Frame-Options", "DENY")
	// Monaco Editor в панели Review грузится с cdn.jsdelivr.net (script/style/
	// font), воркеры создаются blob'-прокси (worker-src blob:) и читают шрифты
	// как data:-URL.
	h.Set("Content-Security-Policy", "default-src 'self'; "+
		"style-src 'self' 'unsafe-inline' "+monacoCSPHost+"; "+
		"script-src 'self' "+monacoCSPHost+"; "+
		"img-src 'self' data:; "+
		"font-src 'self' data: "+monacoCSPHost+"; "+
		"worker-src 'self' blob:; "+
		"connect-src 'self' "+monacoCSPHost+"; "+
		"frame-ancestors 'none'")

	// Защита от DNS rebinding: сервер на loopback отвечает только на localhost-имена.
	if !s.opts.AllowAnyHost && !isLoopbackHost(r.Host) {
		http.Error(w, "forbidden host", http.StatusForbidden)
		return
	}

	// Аутентификация (все эндпоинты кроме /healthz).
	if r.URL.Path != "/healthz" && s.webCfg.Auth.Enabled && s.webCfg.Auth.Configured() && !s.webCfg.Auth.check(r) {
		h.Set("WWW-Authenticate", s.webCfg.Auth.realm())
		writeError(w, http.StatusUnauthorized, "требуется аутентификация")
		return
	}

	// Изменяющие запросы: только JSON и только с того же origin (CSRF).
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		if origin := r.Header.Get("Origin"); origin != "" {
			u, err := url.Parse(origin)
			if err != nil || u.Host != r.Host {
				http.Error(w, "forbidden origin", http.StatusForbidden)
				return
			}
		}
		if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			writeError(w, http.StatusUnsupportedMediaType, "content-type must be application/json")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	}

	// Сессия + rate limiting для API.
	if strings.HasPrefix(r.URL.Path, "/api/") {
		id, created := sessionIDFromRequest(r)
		s.sessions.GetOrCreate(id)
		s.sessions.Touch(id)
		if !s.limiter.Allow(id, time.Now()) {
			writeError(w, http.StatusTooManyRequests, "слишком много запросов; лимит в минуту исчерпан")
			return
		}
		if created {
			s.setSessionCookie(w, id)
		}
		r = r.WithContext(context.WithValue(r.Context(), sessionCtxKey{}, id))
	}

	s.mux.ServeHTTP(w, r)
}

// isLoopbackHost — host[:port] указывает на localhost / 127.0.0.0/8 / ::1.
func isLoopbackHost(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// IsLoopbackAddr сообщает, что адрес прослушивания (host:port) — loopback.
func IsLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil || host == "" {
		return false // «:8080» слушает все интерфейсы
	}
	return isLoopbackHost(host)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// decodeJSON читает тело запроса; ошибка уже отправлена клиенту.
func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeError(w, http.StatusRequestEntityTooLarge, "слишком большой запрос")
		} else {
			writeError(w, http.StatusBadRequest, "некорректный JSON: "+err.Error())
		}
		return false
	}
	return true
}

type messageDTO struct {
	Role string `json:"role"`
	Text string `json:"content"`
}

// handleState — состояние для первой отрисовки: история, модель, лимиты,
// снимок сессии (этап, статусы, сборка), активный проект и каталог
// воркспейса.
func (s *Server) handleState(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()

	hist := make([]messageDTO, 0, len(s.history))
	for _, m := range s.history {
		hist = append(hist, messageDTO{Role: m.Role, Text: m.Content})
	}

	sid := sessionCtxID(r)
	sess, _ := s.sessions.Snapshot(sid)

	var activeProject *domain.Project
	if s.projects != nil {
		activeProject, _ = s.projects.Active()
	}

	out := map[string]any{
		"model":          s.effectiveLocked().Model,
		"maxTokens":      s.cfg.MaxTokens,
		"busy":           s.busy,
		"history":        hist,
		"session_id":     sid,
		"current_stage":  sess.CurrentStage,
		"stage_statuses": sess.StageStatuses,
		"build":          sess.Build,
		"active_project": activeProject,
	}
	if s.workspace != nil {
		out["workspace_dir"] = s.workspace.Dir()
	}
	writeJSON(w, http.StatusOK, out)
}

// handleClear очищает историю и сбрасывает прогресс стриминга.
func (s *Server) handleClear(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Во время стриминга очистка обнулила бы историю, а завершившийся
	// поток дописал бы частичный ответ поверх пустой — тот же guard,
	// что у /api/chat и PUT /api/settings.
	if s.busy {
		writeError(w, http.StatusConflict, "предыдущий ответ ещё генерируется")
		return
	}

	s.history = nil
	s.persistLocked()
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// withTimeout — вспомогательный контекст для коротких запросов.
func withTimeout(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, testTimeout)
}
