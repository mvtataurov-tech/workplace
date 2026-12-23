// AGENT-UI-01: раннер агента для TUI.
//
// Запускает agent.Agent.Run в горутине (UI не блокируется) и мостит колбэки
// агента в сообщения bubbletea через pump-канал (паттерн BuildModel):
// мысли, вызовы инструментов, результаты, прогресс и запросы подтверждения.
// ApprovalCallback пушит agentApprovalMsg и блокируется до решения
// пользователя (AgentRun.Respond) или таймаута/отмены контекста.
package ui

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/mvtataurov-tech/workplace/internal/app/agent"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// agentPumpBuffer — буферизация канала сообщений между горутинами.
const agentPumpBuffer = 256

// AgentRunner — зависимости и запуск агента из TUI.
type AgentRunner struct {
	llm      agent.LLMProvider
	registry *agent.ToolRegistry
	cfg      agent.AgentConfig
	workDir  string
	store    *agent.SessionStore
	notifier *agent.Notifier
	sound    bool // звуковой сигнал (BEL) при завершении
}

// NewAgentRunner создаёт раннер: llm — провайдер модели, registry — набор
// инструментов агента (nil — только attempt_completion), cfg — конфигурация.
func NewAgentRunner(llm agent.LLMProvider, registry *agent.ToolRegistry, cfg agent.AgentConfig) *AgentRunner {
	return &AgentRunner{llm: llm, registry: registry, cfg: cfg, sound: true}
}

// SetWorkDir задаёт корень проекта (сохранение сессий агентом).
func (r *AgentRunner) SetWorkDir(dir string) { r.workDir = dir }

// SetStore задаёт хранилище сессий для истории («agent history»).
func (r *AgentRunner) SetStore(store *agent.SessionStore) { r.store = store }

// SetNotifier задаёт webhook-уведомления о завершении сессий.
func (r *AgentRunner) SetNotifier(n *agent.Notifier) { r.notifier = n }

// SetSound включает/выключает звуковой сигнал при завершении.
func (r *AgentRunner) SetSound(on bool) { r.sound = on }

// SoundEnabled — включён ли звуковой сигнал.
func (r *AgentRunner) SoundEnabled() bool { return r.sound }

// History возвращает последние сессии агента (новые сверху).
func (r *AgentRunner) History(limit int) ([]*agent.UISession, error) {
	if r.store == nil {
		return nil, errors.New("agent: хранилище сессий не настроено")
	}
	return r.store.List(limit)
}

// LoadSession загружает сессию по ID (для «agent resume <id>»).\func (r *AgentRunner) LoadSession(id string) (*agent.UISession, error) {
	if r.store == nil {
		return nil, errors.New("agent: хранилище сессий не настроено")
	}
	return r.store.Get(strings.TrimSpace(id))
}

// AgentRun — активный (или завершившийся) запуск агента.
type AgentRun struct {
	id            string
	task          string
	startedAt     time.Time
	maxIterations int
	pump          chan tea.Msg
	cancel        context.CancelFunc
	usage         *agent.UsageGuard

	mu           sync.Mutex
	approvalResp chan bool // канал ответа на текущий запрос подтверждения
}

// ID — идентификатор сессии запуска.
func (run *AgentRun) ID() string { return run.id }

// Task — задача запуска.
func (run *AgentRun) Task() string { return run.task }

// MaxIterations — лимит итераций ReAct-цикла.
func (run *AgentRun) MaxIterations() int { return run.maxIterations }

// Pump — канал сообщений панели: App читает из него и доставляет в Update.
func (run *AgentRun) Pump() <-chan tea.Msg { return run.pump }

// Cancel отменяет выполнение агента через context (Ctrl+C).
func (run *AgentRun) Cancel() {
	if run.cancel != nil {
		run.cancel()
	}
}

// Respond передаёт решение пользователя по подтверждению операции.
// Без ожидающего запроса — no-op.
func (run *AgentRun) Respond(approved bool) {
	run.mu.Lock()
	resp := run.approvalResp
	run.approvalResp = nil
	run.mu.Unlock()
	if resp != nil {
		select {
		case resp <- approved:
		default:
		}
	}
}

// send пушит сообщение в насос (блокирующий: App читает канал непрерывно).
func (run *AgentRun) send(msg tea.Msg) { run.pump <- msg }

// Start запускает агента в горутине и возвращает управление сразу.
func (r *AgentRunner) Start(task string) (*AgentRun, error) {
	if r.llm == nil {
		return nil, errors.New("agent: LLM-провайдер не настроен")
	}
	task = strings.TrimSpace(task)
	if task == "" {
		return nil, errors.New("agent: пустая задача")
	}

	// Эффективные лимиты — из нормализованной политики безопасности.
	sec := r.cfg.SecurityPolicyWithDefaults()
	maxIter := sec.MaxIterations
	if maxIter <= 0 {
		maxIter = agent.DefaultMaxIterations
	}

	id := newAgentRunID()
	ctx, cancel := context.WithCancel(context.Background())
	run := &AgentRun{
		id:            id,
		task:          task,
		startedAt:     time.Now(),
		maxIterations: maxIter,
		pump:          make(chan tea.Msg, agentPumpBuffer),
		cancel:        cancel,
		usage:         agent.NewUsageGuard(sec.MaxTokensPerSession, sec.MaxCostUSD),
	}

	// Колбэки вызываются последовательно из одной горутины агента —
	// локальные переменные lastTool/stepStart безопасны без мьютекса.
	var lastTool string
	var stepStart time.Time

	sendProgress := func(iteration int) {
		snap := run.usage.Snapshot()
		run.send(agentProgressMsg{
			iteration:     iteration,
			tokensUsed:    snap.TotalTokens,
			maxTokens:     run.usage.MaxTokens(),
			maxIterations: maxIter,
		})
	}

	deps := agent.AgentDeps{
		LLM:       r.llm,
		Registry:  r.registry,
		WorkDir:   r.workDir,
		SessionID: id,
		Usage:     run.usage,
		Callbacks: agent.AgentCallbacks{
			OnThought: func(iteration int, text string) {
				run.send(agentThoughtMsg{iteration: iteration, text: text})
				sendProgress(iteration)
			},
			OnStepStart: func(iteration int, toolName string, args map[string]any) {
				lastTool = toolName
				stepStart = time.Now()
				risk := agent.ClassifyOperation(toolName, args)
				run.send(agentToolCallMsg{
					iteration: iteration,
					name:      toolName,
					args:      redactArgsJSON(args),
					risk:      risk.String(),
				})
			},
			OnObservation: func(iteration int, res *agent.ToolResult) {
				dur := int64(0)
				if !stepStart.IsZero() {
					dur = time.Since(stepStart).Milliseconds()
				}
				isErr := false
				output := ""
				if res != nil {
					isErr = res.IsError
					output = res.Output
				}
				run.send(agentToolResultMsg{
					iteration:  iteration,
					name:       lastTool,
					output:     output,
					isError:    isErr,
					durationMS: dur,
				})
			},
		},
		// Подтверждение рискованных операций (AGENT-UI-01): пуш в UI и
		// блокировка до решения пользователя, таймаута или отмены.
		Approval: func(actx context.Context, req agent.ApprovalRequest) (bool, error) {
			resp := make(chan bool, 1)
			run.mu.Lock()
			run.approvalResp = resp
			run.mu.Unlock()
			defer func() {
				run.mu.Lock()
				if run.approvalResp == resp {
					run.approvalResp = nil
				}
				run.mu.Unlock()
			}()

			run.send(agentApprovalMsg{req: req})
			select {
			case ok := <-resp:
				return ok, nil
			case <-actx.Done():
				// Approver оборачивает контекст таймаутом (5 минут):
				// DeadlineExceeded превращается в ApprovalTimeoutError.
				return false, actx.Err()
			}
		},
	}

	a := agent.NewAgent(r.cfg, deps)

	go func() {
		defer close(run.pump)
		res, err := a.Run(ctx, task)
		r.finish(run, res, err)
	}()
	return run, nil
}

// finish фиксирует итог запуска: сообщение done в UI, сохранение сессии
// в хранилище и webhook-уведомление.
func (r *AgentRunner) finish(run *AgentRun, res *agent.AgentResult, err error) {
	status := agent.SessionStatusCompleted
	errMsg := ""
	switch {
	case errors.Is(err, agent.ErrUserCancelled):
		status = agent.SessionStatusCancelled
	case err != nil:
		status = agent.SessionStatusFailed
		errMsg = err.Error()
	}

	// Сначала сообщение в UI (пользователь видит итог сразу), затем диск.
	run.send(agentDoneMsg{result: res, err: err})

	now := time.Now()
	sess := &agent.UISession{
		ID:          run.id,
		Task:        run.task,
		StartedAt:   run.startedAt,
		CompletedAt: &now,
		Status:      status,
	}
	if res != nil {
		sess.Iterations = res.Iterations
		sess.TokensUsed = res.TotalTokens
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

	if r.store != nil {
		if err := r.store.Save(sess); err != nil {
			// Не фатально: сессия уже показана в UI.
			_ = err
		}
	}
	if r.notifier.Enabled() {
		_ = r.notifier.Notify(sess)
	}
	_ = errMsg // используется аудит-логом агента; здесь — для читаемости
}

// newAgentRunID генерирует идентификатор сессии: 16 hex-символов.
func newAgentRunID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%016x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

// redactArgsJSON сериализует аргументы инструмента с маскировкой секретов.
func redactArgsJSON(args map[string]any) string {
	if len(args) == 0 {
		return "{}"
	}
	b, err := json.Marshal(args)
	if err != nil {
		return "{}"
	}
	return llm.RedactSecrets(string(b))
}
