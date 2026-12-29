// AGENT-UI-03/04: сервис сессий AI-агента для веб-интерфейса.
//
// Каждый запуск агента — отдельная сессия: ReAct-цикл исполняется в горутине,
// колбэки агента транслируются подписчикам SSE (thought, tool_call,
// tool_result, approval_required, completed, error, cancelled). События
// буферизуются для опоздавших подписчиков и реплея при переподключении.
// Подтверждение рискованных операций: SSE-событие approval_required +
// REST POST /api/agent/session/{id}/approve.
//
// Интеграция с воркспейсами (app.WorkspaceManager): контекст сессии
// производный от поколения фоновых задач менеджера — переключение проекта
// отменяет активные сессии (context canceled); каждая сессия регистрируется
// через Track, чтобы SwitchWorkspace дождал её завершения; RebindDir
// перепривязывает рабочую директорию и корни файловых инструментов.
package web

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mvtataurov-tech/workplace/internal/app"
	"github.com/mvtataurov-tech/workplace/internal/app/agent"
	"github.com/mvtataurov-tech/workplace/internal/app/agent/tools"
	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/git"
)

// Типы SSE-событий агента (AGENT-UI-04).
const (
	AgentEventThought          = "thought"
	AgentEventToolCall         = "tool_call"
	AgentEventToolResult       = "tool_result"
	AgentEventApprovalRequired = "approval_required"
	AgentEventCompleted        = "completed"
	AgentEventError            = "error"
	AgentEventCancelled        = "cancelled"
)

const (
	// agentEventBuffer — глубина буфера событий сессии (реплей подписчикам).
	agentEventBuffer = 1000
	// agentSubBuffer — буферизация канала одного SSE-подписчика.
	agentSubBuffer = 256
)

// AgentStreamEvent — событие стрима агента для SSE-клиентов.
type AgentStreamEvent struct {
	Type string `json:"type"`
	Data any    `json:"data,omitempty"`
}

// ApprovalDTO — ожидающее подтверждение в снапшоте сессии.
type ApprovalDTO struct {
	RequestID string `json:"request_id"`
	Tool      string `json:"tool"`
	Risk      string `json:"risk"`
	Reason    string `json:"reason,omitempty"`
}

// pendingApproval — блокирующий запрос подтверждения операции.
type pendingApproval struct {
	ID   string
	Req  agent.ApprovalRequest
	Resp chan bool
}

// webAgentSession — одна сессия агента в памяти сервиса.
type webAgentSession struct {
	mu         sync.Mutex
	id         string
	task       string
	status     string // running|completed|cancelled|failed
	iteration  int
	tokensUsed int
	startedAt  time.Time
	finishedAt *time.Time
	errMsg     string
	result     *agent.AgentResult
	events     []AgentStreamEvent
	subs       map[uint64]chan AgentStreamEvent
	nextSub    uint64
	cancel     context.CancelFunc
	approval   *pendingApproval
	workspace  *agentWorkspace // изоляция git (nil — выключена)
}

func newWebAgentSession(id, task string) *webAgentSession {
	return &webAgentSession{
		id:        id,
		task:      task,
		status:    agent.SessionStatusRunning,
		startedAt: time.Now(),
		subs:      make(map[uint64]chan AgentStreamEvent),
	}
}

// emit добавляет событие в буфер и рассылает подписчикам (drop при переполнении).
func (s *webAgentSession) emit(ev AgentStreamEvent) {
	s.mu.Lock()
	if len(s.events) >= agentEventBuffer {
		s.events = s.events[1:]
	}
	s.events = append(s.events, ev)
	subs := make([]chan AgentStreamEvent, 0, len(s.subs))
	for _, ch := range s.subs {
		subs = append(subs, ch)
	}
	s.mu.Unlock()

	for _, ch := range subs {
		select {
		case ch <- ev:
		default: // медленный клиент — пропускаем событие (реплей через REST)
		}
	}
}

// subscribe регистрирует SSE-подписчика; второй результат — отписка.
func (s *webAgentSession) subscribe() (<-chan AgentStreamEvent, func()) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.nextSub++
	id := s.nextSub
	ch := make(chan AgentStreamEvent, agentSubBuffer)
	s.subs[id] = ch
	return ch, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		// Канал не закрываем: emit шлёт в него вне блокировки по снимку
		// подписчиков — закрытие здесь дало бы send on closed channel при
		// отключении клиента. После удаления из map канал собирает GC,
		// когда emit отпустит ссылку; получатель завершается по контексту.
		delete(s.subs, id)
	}
}

// buffered — копия буфера событий (для реплея при подключении).
func (s *webAgentSession) buffered() []AgentStreamEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]AgentStreamEvent(nil), s.events...)
}

// snapshot — состояние сессии для GET /api/agent/session/{id}.
func (s *webAgentSession) snapshot() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()

	out := map[string]any{
		"id":          s.id,
		"task":        s.task,
		"status":      s.status,
		"iteration":   s.iteration,
		"tokens_used": s.tokensUsed,
		"started_at":  s.startedAt,
	}
	if s.finishedAt != nil {
		out["completed_at"] = *s.finishedAt
	}
	if s.errMsg != "" {
		out["error"] = s.errMsg
	}
	if s.approval != nil {
		out["approval"] = ApprovalDTO{
			RequestID: s.approval.ID,
			Tool:      s.approval.Req.ToolName,
			Risk:      s.approval.Req.Risk.String(),
			Reason:    s.approval.Req.Reason,
		}
	}
	if s.result != nil {
		out["result"] = map[string]any{
			"final_answer":  s.result.FinalAnswer,
			"files_changed": s.result.FilesChanged,
			"iterations":    s.result.Iterations,
			"tokens_used":   s.result.TotalTokens,
			"duration_ms":   s.result.Duration.Milliseconds(),
		}
	}
	if s.workspace != nil {
		out["requires_review"] = s.workspace.requiresReview
		out["workspace"] = workspaceDTO(s.workspace)
	}
	// События — для восстановления UI после перезагрузки страницы.
	out["events"] = append([]AgentStreamEvent(nil), s.events...)
	return out
}

// workspaceDTO — состояние изоляции для снапшота и событий.
func workspaceDTO(ws *agentWorkspace) map[string]any {
	return map[string]any{
		"original_branch": ws.originalBranch,
		"branch":          ws.branch,
		"stash_saved":     ws.stashRef != "",
		"review_status":   ws.reviewStatus,
	}
}

// finish фиксирует итог сессии: статус, терминальное событие, сохранение
// в хранилище и webhook-уведомление.
func (s *webAgentSession) finish(res *agent.AgentResult, err error, store *agent.SessionStore, notifier *agent.Notifier) {
	now := time.Now()
	status := agent.SessionStatusCompleted
	errMsg := ""
	switch {
	case errors.Is(err, agent.ErrUserCancelled):
		status = agent.SessionStatusCancelled
	case err != nil:
		status = agent.SessionStatusFailed
		errMsg = err.Error()
	}

	// Итоговое состояние под блокировкой; счётчики копируются в локальные,
	// чтобы терминальные события не читали поля без мьютекса.
	s.mu.Lock()
	if res != nil {
		s.iteration = res.Iterations
		s.tokensUsed = res.TotalTokens
	}
	s.status = status
	s.finishedAt = &now
	s.errMsg = errMsg
	s.result = res
	s.approval = nil
	s.cancel = nil
	iteration, tokens := s.iteration, s.tokensUsed
	ws := s.workspace
	s.mu.Unlock()

	// Терминальное SSE-событие.
	switch status {
	case agent.SessionStatusCancelled:
		s.emit(AgentStreamEvent{Type: AgentEventCancelled, Data: map[string]any{}})
	case agent.SessionStatusFailed:
		s.emit(AgentStreamEvent{Type: AgentEventError, Data: map[string]any{
			"message": errMsg,
			"code":    "agent_error",
		}})
	default:
		summary := ""
		var files []string
		if res != nil {
			summary = res.FinalAnswer
			files = res.FilesChanged
		}
		data := map[string]any{
			"summary":       summary,
			"files_changed": files,
			"tokens_used":   tokens,
			"iterations":    iteration,
		}
		if ws != nil {
			data["requires_review"] = ws.requiresReview
			data["workspace"] = workspaceDTO(ws)
		}
		s.emit(AgentStreamEvent{Type: AgentEventCompleted, Data: data})
	}

	// История (AGENT-UI-06) и webhook.
	sess := &agent.UISession{
		ID:          s.id,
		Task:        s.task,
		StartedAt:   s.startedAt,
		CompletedAt: &now,
		Status:      status,
		Iterations:  iteration,
		TokensUsed:  tokens,
	}
	if res != nil {
		sess.Messages = res.Messages
		sess.Result = &agent.SessionResult{
			FinalAnswer:  res.FinalAnswer,
			FilesChanged: res.FilesChanged,
			Iterations:   res.Iterations,
			TokensUsed:   res.TotalTokens,
			DurationMS:   res.Duration.Milliseconds(),
		}
	} else {
		sess.Result = &agent.SessionResult{}
	}
	if store != nil {
		_ = store.Save(sess)
	}
	if notifier.Enabled() {
		_ = notifier.Notify(sess)
	}
}

// --- AgentService -------------------------------------------------------------

// AgentService управляет сессиями агента веб-интерфейса.
type AgentService struct {
	mu       sync.Mutex
	sessions map[string]*webAgentSession

	llm        agent.LLMProvider
	llmSource  func() agent.LLMProvider // источник провайдера, читаемый при каждом запуске (nil — используется llm)
	registry   *agent.ToolRegistry
	cfg        agent.AgentConfig
	workDir    string
	store      *agent.SessionStore
	notifier   *agent.Notifier
	fileTools  []tools.RootSetter // файловые инструменты для перепривязки корня (RebindDir)

	// rootCtx — корневой сигнальный контекст приложения (SIGINT/SIGTERM из
	// точки входа, SetRootContext): его отмена отменяет все активные сессии —
	// горутины ReAct-цикла и shell-процессы внутри инструментов, — чтобы
	// фоновые задачи не выживали после остановки сервера.
	// nil → context.Background() (обратная совместимость).
	rootCtx context.Context

	// projectMode — режим активного проекта (nil — ModeProduction).
	// В режиме «Сталкер» порог автоподтверждения опускается до RiskSafe:
	// чтение/поиск выполняются без запроса, запись файлов и shell-команды
	// требуют подтверждения пользователя.
	projectMode func() domain.ProjectMode
	log         *slog.Logger

	// git — изоляция рабочего пространства (nil — выключена): stash
	// изменений пользователя + ветка agent/wip-* на время сессии.
	git      *git.GitManager
	wsMu     sync.Mutex // сериализует операции с workspace
	activeWS string     // сессия, владеющая workspace ("" — свободен)

	// workspace — менеджер воркспейсов (nil — выключен): контекст сессии
	// дополнительно производный от его поколения фоновых задач (переключение
	// проекта отменяет активные сессии с context canceled), а сама сессия
	// регистрируется через Track, чтобы SwitchWorkspace дождал её завершения.
	workspace *app.WorkspaceManager

	streamKeepalive time.Duration // период ping'ов SSE-потока
}

// NewAgentService создаёт сервис: llm — провайдер модели, registry — набор
// инструментов (nil — только attempt_completion), cfg — конфигурация агента.
func NewAgentService(llm agent.LLMProvider, registry *agent.ToolRegistry, cfg agent.AgentConfig) *AgentService {
	return &AgentService{
		sessions:        make(map[string]*webAgentSession),
		llm:             llm,
		registry:        registry,
		cfg:             cfg,
		log:             slog.New(slog.NewTextHandler(io.Discard, nil)),
		streamKeepalive: agent.DefaultStreamKeepalive,
	}
}

// SetLLMSource задаёт источник провайдера, читаемый при каждом запуске:
// агент следует настройкам (endpoint, модель, ключ) без перезапуска.
func (s *AgentService) SetLLMSource(f func() agent.LLMProvider) { s.llmSource = f }

// provider — провайдер модели для нового запуска.
func (s *AgentService) provider() agent.LLMProvider {
	if s.llmSource != nil {
		return s.llmSource()
	}
	return s.llm
}

// SetRootContext задаёт корневой сигнальный контекст приложения: его отмена
// (SIGINT/SIGTERM из точки входа — signal.NotifyContext) отменяет все
// активные сессии агента: горутины ReAct-цикла и shell-процессы внутри
// инструментов. nil игнорируется.
func (s *AgentService) SetRootContext(ctx context.Context) {
	if ctx != nil {
		s.rootCtx = ctx
	}
}

// SetProjectModeProvider задаёт источник режима активного проекта
// (например, ProjectManager.ActiveMode). nil игнорируется.
func (s *AgentService) SetProjectModeProvider(f func() domain.ProjectMode) {
	if f != nil {
		s.projectMode = f
	}
}

// SetLogger задаёт журнал сервиса (nil игнорируется).
func (s *AgentService) SetLogger(l *slog.Logger) {
	if l != nil {
		s.log = l
	}
}

// SetWorkDir задаёт корень проекта (сохранение сессий агентом).
func (s *AgentService) SetWorkDir(dir string) { s.workDir = dir }

// SetStore задаёт хранилище сессий (история GET /api/agent/sessions).
func (s *AgentService) SetStore(store *agent.SessionStore) { s.store = store }

// SetNotifier задаёт webhook-уведомления о завершении сессий.
func (s *AgentService) SetNotifier(n *agent.Notifier) { s.notifier = n }

// SetStreamKeepalive задаёт период keepalive SSE-потока (AGENT-UI-04).
func (s *AgentService) SetStreamKeepalive(d time.Duration) {
	if d > 0 {
		s.streamKeepalive = d
	}
}

// StreamKeepalive — текущий период keepalive.
func (s *AgentService) StreamKeepalive() time.Duration {
	return s.streamKeepalive
}

// AgentRunRequest — тело POST /api/agent/run.
type AgentRunRequest struct {
	Task   string             `json:"task"`
	Config *agent.AgentConfig `json:"config,omitempty"` // переопределение конфигурации
}

// Run запускает агента в горутине и возвращает сессию немедленно.
func (s *AgentService) Run(req AgentRunRequest) (*webAgentSession, error) {
	task := strings.TrimSpace(req.Task)
	if task == "" {
		return nil, errors.New("agent: пустая задача")
	}
	provider := s.provider()
	if provider == nil {
		return nil, errors.New("agent: LLM-провайдер не настроен")
	}

	cfg := s.cfg
	if req.Config != nil && strings.TrimSpace(req.Config.Model) != "" {
		merged := cfg
		merged.Model = req.Config.Model
		cfg = merged
	}
	sec := cfg.SecurityPolicyWithDefaults()

	// Режим активного проекта: «Сталкер» — упрощённое одобрение
	// (авто только чтение/поиск; запись файлов и shell — с подтверждением).
	mode := domain.ModeProduction
	if s.projectMode != nil {
		mode = s.projectMode()
	}
	if mode == domain.ModeStalker {
		sec = sec.WithAutoApproveRisk(agent.RiskSafe)
	}

	id := newSessionID()
	s.log.Info("agent: запуск сессии", "session", id, "mode", string(mode))
	sess := newWebAgentSession(id, task)
	// Контекст сессии: корневой сигнальный контекст приложения (отмена
	// SIGINT/SIGTERM из точки входа гасит горутину агента и shell-процессы
	// внутри инструментов) плюс, при воркспейсах, поколение фоновых задач:
	// переключение проекта отменяет активные сессии (context canceled).
	baseCtx := s.rootCtx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	ctx, cancel := context.WithCancel(baseCtx)
	sess.cancel = cancel
	if s.workspace != nil {
		// Второй источник отмены: SwitchWorkspace отменяет поколение.
		// Наблюдатель освобождается при завершении сессии, чтобы не держать
		// контекст воркспейса (context.AfterFunc — Go 1.21+).
		stopWatch := context.AfterFunc(s.workspace.BackgroundContext(), cancel)
		_ = context.AfterFunc(ctx, func() { stopWatch() })
	}
	usage := agent.NewUsageGuard(sec.MaxTokensPerSession, sec.MaxCostUSD)

	// Колбэки вызываются последовательно из одной горутины агента.
	var lastTool string
	var stepStart time.Time

	// Эффективный лимит итераций — как в Agent.maxIterations: явный лимит
	// политики перекрывает конфигурацию, иначе действует конфигурация.
	maxIter := sec.MaxIterations
	if maxIter <= 0 {
		maxIter = cfg.MaxIterations
	}
	if maxIter <= 0 {
		maxIter = agent.DefaultMaxIterations
	}

	emitProgress := func(iteration int) {
		snap := usage.Snapshot()
		sess.emit(AgentStreamEvent{Type: "progress", Data: map[string]any{
			"iteration":      iteration,
			"tokens_used":    snap.TotalTokens,
			"max_tokens":     usage.MaxTokens(),
			"max_iterations": maxIter,
		}})
	}

	deps := agent.AgentDeps{
		LLM:       provider,
		Registry:  s.registry,
		WorkDir:   s.workDir,
		SessionID: id,
		Usage:     usage,
		Security:  &sec,

		// Подтверждение рискованных операций (AGENT-UI-03/04): SSE-событие
		// approval_required и блокировка до POST .../approve или таймаута.
		Approval: func(actx context.Context, req agent.ApprovalRequest) (bool, error) {
			pa := &pendingApproval{ID: newSessionID(), Req: req, Resp: make(chan bool, 1)}
			sess.mu.Lock()
			sess.approval = pa
			sess.mu.Unlock()
			defer func() {
				sess.mu.Lock()
				if sess.approval == pa {
					sess.approval = nil
				}
				sess.mu.Unlock()
			}()

			sess.emit(AgentStreamEvent{Type: AgentEventApprovalRequired, Data: map[string]any{
				"request_id": pa.ID,
				"tool":       req.ToolName,
				"args":       req.Args,
				"risk":       req.Risk.String(),
				"reason":     req.Reason,
			}})
			select {
			case ok := <-pa.Resp:
				return ok, nil
			case <-actx.Done():
				return false, actx.Err()
			}
		},

		Callbacks: agent.AgentCallbacks{
			OnThought: func(iteration int, text string) {
				sess.mu.Lock()
				sess.iteration = iteration
				sess.tokensUsed = usage.Snapshot().TotalTokens
				sess.mu.Unlock()
				sess.emit(AgentStreamEvent{Type: AgentEventThought, Data: map[string]any{
					"iteration": iteration,
					"content":   text,
				}})
				emitProgress(iteration)
			},
			OnStepStart: func(iteration int, toolName string, args map[string]any) {
				lastTool = toolName
				stepStart = time.Now()
				risk := agent.ClassifyOperation(toolName, args)
				sess.mu.Lock()
				sess.iteration = iteration
				sess.mu.Unlock()
				sess.emit(AgentStreamEvent{Type: AgentEventToolCall, Data: map[string]any{
					"name": toolName,
					"args": args,
					"risk": risk.String(),
				}})
			},
			OnObservation: func(iteration int, res *agent.ToolResult) {
				dur := int64(0)
				if !stepStart.IsZero() {
					dur = time.Since(stepStart).Milliseconds()
				}
				isErr, output := false, ""
				if res != nil {
					isErr, output = res.IsError, res.Output
				}
				sess.emit(AgentStreamEvent{Type: AgentEventToolResult, Data: map[string]any{
					"name":        lastTool,
					"output":      output,
					"is_error":    isErr,
					"duration_ms": dur,
				}})
				emitProgress(iteration)
			},
		},
	}

	a := agent.NewAgent(cfg, deps)

	// Изоляция workspace до старта: stash изменений пользователя + ветка
	// agent/wip-*. Ошибка — workspace занят другой сессией (409 в API).
	if err := s.beginWorkspace(sess); err != nil {
		return nil, err
	}

	s.mu.Lock()
	s.sessions[id] = sess
	s.mu.Unlock()

	// Сессия регистрируется в менеджере воркспейсов: SwitchWorkspace ждёт
	// её завершения (откат workspace и фиксацию статуса), прежде чем
	// перепривязывать сервисы к новому проекту.
	var bgDone func()
	if s.workspace != nil {
		bgDone = s.workspace.Track()
	}
	go func() {
		if bgDone != nil {
			defer bgDone()
		}
		res, err := a.Run(ctx, task)
		// Пост-условия git до фиксации статуса: к моменту completed/cancelled
		// рабочее пространство уже приведено в итоговое состояние.
		s.finalizeWorkspace(sess, err)
		sess.finish(res, err, s.store, s.notifier)
	}()
	return sess, nil
}

// Get возвращает сессию по ID.
func (s *AgentService) Get(id string) (*webAgentSession, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[id]
	return sess, ok
}

// Cancel отменяет запущенную сессию (статус фиксирует горутина агента).
func (s *AgentService) Cancel(id string) bool {
	sess, ok := s.Get(id)
	if !ok {
		return false
	}
	sess.mu.Lock()
	cancel := sess.cancel
	running := sess.status == agent.SessionStatusRunning
	sess.mu.Unlock()
	if !running || cancel == nil {
		return false
	}
	cancel()
	return true
}

// Approve передаёт решение пользователя по ожидающему подтверждению.
func (s *AgentService) Approve(id string, approved bool) bool {
	sess, ok := s.Get(id)
	if !ok {
		return false
	}
	sess.mu.Lock()
	pa := sess.approval
	sess.mu.Unlock()
	if pa == nil {
		return false
	}
	select {
	case pa.Resp <- approved:
		return true
	default:
		return false
	}
}

// AgentSessionSummary — краткая запись сессии для списка истории.
type AgentSessionSummary struct {
	ID             string     `json:"id"`
	Task           string     `json:"task"`
	Status         string     `json:"status"`
	Iterations     int        `json:"iterations"`
	TokensUsed     int        `json:"tokens_used"`
	StartedAt      time.Time  `json:"started_at"`
	CompletedAt    *time.Time `json:"completed_at,omitempty"`
	RequiresReview bool       `json:"requires_review,omitempty"`
}

// List возвращает историю сессий: активные и завершённые за время жизни
// сервиса плюс сохранённые на диске (без дубликатов), новые сверху.
func (s *AgentService) List() []AgentSessionSummary {
	s.mu.Lock()
	mem := make([]*webAgentSession, 0, len(s.sessions))
	for _, sess := range s.sessions {
		mem = append(mem, sess)
	}
	s.mu.Unlock()

	out := make([]AgentSessionSummary, 0, len(mem))
	seen := make(map[string]bool, len(mem))
	for _, sess := range mem {
		sess.mu.Lock()
		summary := AgentSessionSummary{
			ID:          sess.id,
			Task:        sess.task,
			Status:      sess.status,
			Iterations:  sess.iteration,
			TokensUsed:  sess.tokensUsed,
			StartedAt:   sess.startedAt,
			CompletedAt: sess.finishedAt,
		}
		if sess.workspace != nil {
			summary.RequiresReview = sess.workspace.requiresReview
		}
		out = append(out, summary)
		seen[sess.id] = true
		sess.mu.Unlock()
	}

	if s.store != nil {
		stored, err := s.store.List(20)
		if err == nil {
			for _, st := range stored {
				if seen[st.ID] {
					continue
				}
				res := AgentSessionSummary{
					ID: st.ID, Task: st.Task, Status: st.Status,
					Iterations: st.Iterations, TokensUsed: st.TokensUsed,
					StartedAt: st.StartedAt, CompletedAt: st.CompletedAt,
				}
				out = append(out, res)
				seen[st.ID] = true
			}
		}
	}

	sort.Slice(out, func(i, j int) bool { return out[i].StartedAt.After(out[j].StartedAt) })
	return out
}