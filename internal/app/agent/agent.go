package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/mvtataurov-tech/workplace/internal/app/agent/memory"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// LLMProvider — узкий интерфейс провайдера LLM, необходимый агенту:
// только Function Calling. Удовлетворяется llm.LLMProvider целиком.
type LLMProvider interface {
	ChatWithTools(ctx context.Context, messages []llm.Message, tools []llm.Tool, opts llm.ChatOptions) (*llm.Response, error)
}

// AgentCallbacks — колбэки для UI: стриминг мыслей, уведомления о вызовах
// инструментов и блокирующий запрос подтверждения у пользователя.
type AgentCallbacks struct {
	// OnThought вызывается на каждой текстовой (reasoning) части ответа модели.
	OnThought func(iteration int, text string)
	// OnStepStart вызывается перед выполнением инструмента.
	OnStepStart func(iteration int, toolName string, args map[string]any)
	// OnObservation вызывается после получения результата инструмента.
	OnObservation func(iteration int, result *ToolResult)
	// ConfirmUser блокирующий запрос подтверждения у пользователя
	// (используется инструментом ask_user). Возвращает ответ и признак
	// «пользователь подтвердил».
	ConfirmUser func(question string) (string, bool)
	// OnUsageLimit вызывается при исчерпании лимита токенов/стоимости сессии
	// (AGENT-SEC-07): UI уведомляет пользователя и ставит сессию на паузу.
	OnUsageLimit func(snap UsageSnapshot)
}

// AgentDeps — зависимости агента (все через интерфейсы).
type AgentDeps struct {
	LLM       LLMProvider // если также удовлетворяет memory.ChatModel — используется для служебных вызовов Chat (суммаризация, извлечение знаний)
	Registry  *ToolRegistry
	Logger    *slog.Logger // nil → io.Discard
	Callbacks AgentCallbacks
	// WorkDir — корень проекта: если задан, сессия сохраняется в
	// .workplace/agent-sessions/{timestamp}.json.
	WorkDir string

	// Security — политика безопасности (AGENT-SEC-02); nil → DefaultSecurityPolicy.
	Security *SecurityPolicy
	// Approval — блокирующий callback подтверждения рискованных операций
	// у пользователя (AGENT-SEC-03). nil → fail-closed: операции выше
	// AutoApproveRisk отклоняются.
	Approval ApprovalCallback
	// Audit — журнал аудита вызовов инструментов (AGENT-SEC-06); nil → выключен.
	Audit *AuditLogger
	// Usage — страж лимитов токенов/стоимости сессии (AGENT-SEC-07);
	// nil → без ограничения.
	Usage *UsageGuard
	// SessionID — идентификатор сессии для записей аудит-лога.
	SessionID string

	// ShortTerm — краткосрочная память текущей сессии (AGENT-MEM-01):
	// история сообщений с суммаризацией при переполнении контекста.
	// nil → компакция истории байтовым compactHistory как раньше.
	ShortTerm *memory.ShortTermMemory
	// LongTerm — долгосрочная память между сессиями (AGENT-MEM-02):
	// блок «Вспомни из прошлых сессий» в контексте и автоизвлечение знаний
	// после attempt_completion. nil → выключена.
	LongTerm memory.LongTermMemory
	// ProjectContext — опциональный поставщик контекста проекта для
	// buildMessages (AGENT-MEM-07); nil → блок не добавляется.
	ProjectContext func(ctx context.Context, task string) (string, error)
}

// StepLog — запись об одном шаге агента (для журнала и сессии).
type StepLog struct {
	Iteration  int    `json:"iteration"`
	Tool       string `json:"tool,omitempty"`
	Args       string `json:"args,omitempty"` // JSON аргументов с маскировкой секретов
	Result     string `json:"result,omitempty"`
	IsError    bool   `json:"is_error,omitempty"`
	DurationMS int64  `json:"duration_ms"`
}

// AgentResult — итог выполнения задачи.
type AgentResult struct {
	Task             string
	FinalAnswer      string
	FilesChanged     []string // изменённые файлы из attempt_completion (AGENT-COMP-01)
	Iterations       int
	PromptTokens     int
	CompletionTokens int
	TotalTokens      int     // PromptTokens + CompletionTokens (AGENT-SEC-07)
	CostUSD          float64 // стоимость сессии, если её сообщает UsageGuard
	UsageLimited     bool    // цикл остановлен лимитом использования (AGENT-SEC-07)
	Steps            []StepLog
	Messages         []llm.Message // полная история диалога
	Duration         time.Duration
}

// SessionRecord — полная сессия агента для сохранения на диск.
type SessionRecord struct {
	Task             string        `json:"task"`
	StartedAt        time.Time     `json:"started_at"`
	FinishedAt       time.Time     `json:"finished_at"`
	DurationMS       int64         `json:"duration_ms"`
	Model            string        `json:"model"`
	Iterations       int           `json:"iterations"`
	FinalAnswer      string        `json:"final_answer,omitempty"`
	FilesChanged     []string      `json:"files_changed,omitempty"`
	Error            string        `json:"error,omitempty"`
	PromptTokens     int           `json:"prompt_tokens"`
	CompletionTokens int           `json:"completion_tokens"`
	Messages         []llm.Message `json:"messages"`
	Steps            []StepLog     `json:"steps"`
}

// Agent — AI-агент с ReAct-циклом.
type Agent struct {
	cfg        AgentConfig
	deps       AgentDeps
	security   SecurityPolicy     // нормализованная политика (withDefaults применены)
	approver   *Approver          // подтверждение рискованных операций (AGENT-SEC-03)
	summarizer *memory.Summarizer // служебные суммаризации через LLM с кэшем (AGENT-MEM-06)
	chatModel  memory.ChatModel   // deps.LLM, если удовлетворяет ChatModel; nil — служебный Chat недоступен
}

// NewAgent создаёт агента; пустые поля конфигурации заполняются значениями
// по умолчанию, nil-зависимости заменяются безопасными заглушками.
func NewAgent(cfg AgentConfig, deps AgentDeps) *Agent {
	cfg = cfg.withDefaults()
	if deps.Logger == nil {
		deps.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if deps.Registry == nil {
		deps.Registry = NewToolRegistry()
	}
	if deps.Security == nil {
		// Политика из конфигурации агента (секция agent.security);
		// незаполненные поля получают значения по умолчанию.
		pol := cfg.Security.withDefaults()
		deps.Security = &pol
	}
	security := deps.Security.withDefaults()

	// Служебные вызовы Chat (суммаризация, извлечение знаний) доступны,
	// если провайдер удовлетворяет memory.ChatModel (удовлетворяет llm.LLMProvider).
	var summarizer *memory.Summarizer
	var chatModel memory.ChatModel
	if cm, ok := deps.LLM.(memory.ChatModel); ok {
		chatModel = cm
		summarizer = memory.NewSummarizer(cm)
	}

	return &Agent{
		cfg:        cfg,
		deps:       deps,
		security:   security,
		approver:   NewApprover(security, deps.Approval),
		summarizer: summarizer,
		chatModel:  chatModel,
	}
}

// maxIterations — эффективный лимит итераций: политика безопасности перекрывает
// AgentConfig.MaxIterations, если задана явно.
func (a *Agent) maxIterations() int {
	if a.deps.Security != nil && a.deps.Security.MaxIterations > 0 {
		return a.deps.Security.MaxIterations
	}
	return a.cfg.MaxIterations
}

// Run выполняет ReAct-цикл до attempt_completion, текстового финального
// ответа или лимита итераций.
//
// Цикл: buildMessages (системный промпт + долгосрочная память + задача)
// → ChatWithTools с инструментами реестра (+ встроенный attempt_completion)
// → выполнение tool_call'ов → результаты как сообщения role "tool" → повтор.
// Ошибки инструментов не прерывают цикл: они возвращаются модели как негативные
// observations. Каждый вызов инструмента проходит через безопасность
// (AGENT-SEC-01..07). История зеркалится в краткосрочную память и суммаризируется
// при переполнении контекста (AGENT-MEM-01); после успешного завершения —
// автоизвлечение знаний в долгосрочную память (AGENT-MEM-04).
func (a *Agent) Run(ctx context.Context, task string) (*AgentResult, error) {
	start := time.Now()
	result := &AgentResult{Task: task}
	var runErr error

	if err := ctx.Err(); err != nil {
		return result, &UserCancelledError{}
	}

	// Стартовый контекст: системный промпт + память + задача (AGENT-MEM-07).
	base, err := a.buildMessages(ctx, task)
	if err != nil {
		return result, fmt.Errorf("agent: сборка контекста: %w", err)
	}
	messages := append([]llm.Message(nil), base...)

	// push добавляет сообщение в историю и зеркалит его в краткосрочную память.
	push := func(m llm.Message) {
		messages = append(messages, m)
		if a.deps.ShortTerm != nil {
			a.deps.ShortTerm.Add(m)
		}
	}

	toolsList := append(a.deps.Registry.ToOpenAITools(), attemptCompletionTool())

	maxIter := a.maxIterations()
	a.deps.Logger.Info("agent run started",
		"task", truncate(task, 500), "model", a.cfg.Model,
		"max_iterations", maxIter)

	finished := false
	for iteration := 1; iteration <= maxIter && runErr == nil; iteration++ {
		// Отмена через context — на границе каждой итерации.
		if err := ctx.Err(); err != nil {
			runErr = &UserCancelledError{}
			break
		}

		// Управление контекстом (AGENT-MEM-01): суммаризация краткосрочной
		// памяти; если память не подключена — байтовая компакция истории.
		if stm := a.deps.ShortTerm; stm != nil {
			// 0 — бюджет самой памяти (cfg, с которым она создана):
			// переданный лимит не должен перекрывать её настройку.
			if serr := stm.SummarizeIfNeeded(ctx, 0); serr != nil {
				a.deps.Logger.Warn("agent: суммаризация краткосрочной памяти",
					"iteration", iteration, "error", serr.Error())
			} else if stm.Summarized() {
				messages = append(append([]llm.Message(nil), base...), stm.Get()...)
				stm.ConsumeSummarized()
				a.deps.Logger.Info("agent: история сессии суммаризирована",
					"iteration", iteration, "messages", len(stm.Get()))
			}
		} else {
			messages = a.compactHistory(messages)
		}

		opts := llm.ChatOptions{
			Model:     a.cfg.Model,
			MaxTokens: a.cfg.MaxTokensPerStep,
		}
		if a.cfg.Temperature > 0 {
			temp := float32(a.cfg.Temperature)
			opts.Temperature = &temp
		}

		resp, err := a.deps.LLM.ChatWithTools(ctx, messages, toolsList, opts)
		if err != nil {
			switch {
			case errors.Is(err, context.Canceled):
				runErr = &UserCancelledError{}
			default:
				runErr = fmt.Errorf("agent: вызов LLM (итерация %d): %w", iteration, err)
			}
			break
		}

		result.PromptTokens += resp.PromptTokens
		result.CompletionTokens += resp.CompletionTokens
		result.TotalTokens += resp.PromptTokens + resp.CompletionTokens
		result.Iterations = iteration

		// Лимиты сессии (AGENT-SEC-07): токены и стоимость.
		if a.deps.Usage != nil {
			a.deps.Usage.Add(resp.PromptTokens, resp.CompletionTokens)
			snap := a.deps.Usage.Snapshot()
			result.CostUSD = snap.CostUSD
			if a.deps.Usage.Exceeded() {
				result.UsageLimited = true
				a.deps.Logger.Warn("agent: лимит использования сессии исчерпан",
					"tokens", snap.TotalTokens, "limit", a.deps.Usage.MaxTokens())
				if a.deps.Callbacks.OnUsageLimit != nil {
					a.deps.Callbacks.OnUsageLimit(snap)
				}
				runErr = &UsageLimitError{Tokens: snap.TotalTokens, Limit: a.deps.Usage.MaxTokens()}
				break
			}
		}

		// Текстовый ответ без tool_call'ов — финальный ответ модели.
		if len(resp.ToolCalls) == 0 {
			a.emitThought(iteration, resp.Content)
			push(llm.Message{Role: "assistant", Content: resp.Content})
			result.FinalAnswer = resp.Content
			finished = true
			break
		}

		push(llm.Message{
			Role:      "assistant",
			Content:   resp.Content,
			ToolCalls: resp.ToolCalls,
		})

		completed := false
		for _, tc := range resp.ToolCalls {
			// Встроенный инструмент завершения задачи.
			if tc.Name == AttemptCompletionTool {
				result.FinalAnswer = completionResult(tc.Arguments)
				// Список изменённых файлов (AGENT-COMP-01): из аргументов
				// attempt_completion и/или из состояния одноимённого инструмента.
				if files := completionFiles(tc.Arguments); len(files) > 0 {
					result.FilesChanged = files
				}
				push(llm.Message{
					Role: "tool", ToolCallID: tc.ID, Content: "Задача завершена.",
				})
				completed = true
				break
			}

			stepStart := time.Now()
			tr := a.executeTool(ctx, iteration, tc)
			result.Steps = append(result.Steps, StepLog{
				Iteration:  iteration,
				Tool:       tc.Name,
				Args:       redactArgs(tc.Arguments),
				Result:     truncate(llm.RedactSecrets(tr.Output), 2000),
				IsError:    tr.IsError,
				DurationMS: time.Since(stepStart).Milliseconds(),
			})
			push(llm.Message{
				Role:       "tool",
				ToolCallID: tc.ID,
				Content:    tr.Output,
			})
		}
		if completed {
			finished = true
			break
		}
	}

	if runErr == nil && !finished {
		runErr = &MaxIterationsError{Iterations: maxIter}
	}

	// Автоматическое извлечение знаний (AGENT-MEM-04): после успешного
	// завершения задачи агент анализирует сессию и сохраняет ключевые факты.
	if runErr == nil && finished && a.cfg.Memory.AutoExtract && a.deps.LongTerm != nil {
		a.extractKnowledge(ctx, messages)
	}

	result.Duration = time.Since(start)
	result.Messages = messages

	errMsg := ""
	if runErr != nil {
		errMsg = runErr.Error()
	}
	a.deps.Logger.Info("agent run finished",
		"iterations", result.Iterations,
		"duration_ms", result.Duration.Milliseconds(),
		"prompt_tokens", result.PromptTokens,
		"completion_tokens", result.CompletionTokens,
		"error", errMsg)

	a.saveSession(result, messages, runErr)
	return result, runErr
}

// executeTool выполняет один tool_call: поиск в реестре, подтверждение риска
// (AGENT-SEC-01/03), Execute, суммаризация длинного вывода (AGENT-MEM-06)
// и запись в аудит-лог (AGENT-SEC-06). Ошибки не паникуют — превращаются
// в ToolResult с IsError для передачи модели.
func (a *Agent) executeTool(ctx context.Context, iteration int, tc llm.ToolCall) *ToolResult {
	if a.deps.Callbacks.OnStepStart != nil {
		a.deps.Callbacks.OnStepStart(iteration, tc.Name, tc.Arguments)
	}

	tool, ok := a.deps.Registry.Get(tc.Name)
	if !ok {
		notFound := &ToolNotFoundError{Name: tc.Name}
		a.deps.Logger.Warn("agent tool not found",
			"iteration", iteration, "tool", tc.Name, "error", notFound.Error())
		return &ToolResult{
			Output:  fmt.Sprintf("%s. Проверь имя инструмента и повтори вызов.", notFound.Error()),
			IsError: true,
		}
	}

	a.deps.Logger.Info("agent tool call",
		"iteration", iteration, "tool", tc.Name, "args", redactArgs(tc.Arguments))

	stepStart := time.Now()

	// Безопасность (AGENT-SEC-01/03): классификация риска и подтверждение.
	risk := ClassifyOperation(tc.Name, tc.Arguments)
	approvalReq := approvalRequestFor(tc.Name, tc.Arguments)
	approvalReq.Risk = risk

	approved, approvedBy, apErr := a.approver.Request(ctx, approvalReq)
	if apErr != nil {
		a.deps.Logger.Error("agent: подтверждение операции не получено",
			"iteration", iteration, "tool", tc.Name, "error", llm.RedactSecrets(apErr.Error()))
		a.auditToolCall(AuditEntry{
			SessionID: a.deps.SessionID,
			Iteration: iteration,
			ToolName:  tc.Name,
			Args:      tc.Arguments,
			Risk:      risk,
			Approved:  false,
			Duration:  time.Since(stepStart),
			Result:    apErr.Error(),
		})
		return &ToolResult{
			Output:  fmt.Sprintf("%s. Сообщи пользователю и выбери другой способ.", apErr.Error()),
			IsError: true,
			Risk:    risk,
		}
	}
	if !approved {
		rejected := &ApprovalRejectedError{ToolName: tc.Name}
		a.deps.Logger.Info("agent: операция отклонена пользователем",
			"iteration", iteration, "tool", tc.Name)
		a.auditToolCall(AuditEntry{
			SessionID: a.deps.SessionID,
			Iteration: iteration,
			ToolName:  tc.Name,
			Args:      tc.Arguments,
			Risk:      risk,
			Approved:  false,
			Duration:  time.Since(stepStart),
			Result:    rejected.Error(),
		})
		return &ToolResult{
			Output:  fmt.Sprintf("%s. Пользователь не подтвердил операцию — сообщи об этом и выбери другой способ.", rejected.Error()),
			IsError: true,
			Risk:    risk,
		}
	}

	tr, err := tool.Execute(ctx, tc.Arguments)
	if err != nil {
		execErr := &ToolExecutionError{Name: tc.Name, Err: err}
		a.deps.Logger.Error("agent tool execution failed",
			"iteration", iteration, "tool", tc.Name,
			"error", llm.RedactSecrets(execErr.Error()))
		if tr == nil {
			tr = &ToolResult{Output: execErr.Error(), IsError: true}
		} else if !tr.IsError && tr.Output == "" {
			tr.Output = execErr.Error()
		}
		tr.IsError = true
	}
	tr.Risk = risk

	// Суммаризация длинного вывода инструмента (AGENT-MEM-06).
	tr = a.maybeSummarizeToolOutput(ctx, tc.Name, tr)

	a.deps.Logger.Info("agent tool result",
		"iteration", iteration, "tool", tc.Name,
		"result", truncate(llm.RedactSecrets(tr.Output), 2000))

	// Аудит (AGENT-SEC-06).
	resultText := "ok"
	if tr.IsError {
		resultText = truncate(llm.RedactSecrets(tr.Output), 500)
	}
	a.auditToolCall(AuditEntry{
		SessionID:  a.deps.SessionID,
		Iteration:  iteration,
		ToolName:   tc.Name,
		Args:       tc.Arguments,
		Risk:       risk,
		Approved:   true,
		ApprovedBy: approvedBy,
		Duration:   time.Since(stepStart),
		Result:     resultText,
	})

	if a.deps.Callbacks.OnObservation != nil {
		a.deps.Callbacks.OnObservation(iteration, tr)
	}
	return tr
}

// auditToolCall пишет запись о вызове инструмента в аудит-лог (AGENT-SEC-06).
// No-op, если Audit не задан; ошибки записи не прерывают цикл.
func (a *Agent) auditToolCall(entry AuditEntry) {
	if a.deps.Audit == nil {
		return
	}
	entry.SessionID = a.deps.SessionID
	if entry.Timestamp.IsZero() {
		entry.Timestamp = time.Now().UTC()
	}
	if err := a.deps.Audit.Log(entry); err != nil {
		a.deps.Logger.Warn("agent: запись аудит-лога",
			"tool", entry.ToolName, "error", err.Error())
	}
}

// approvalRequestFor строит ApprovalRequest из аргументов вызова инструмента:
// Reason — из аргумента «reason» (если инструмент его принимает), FilesAffected —
// из «path»/«file»/«paths».
func approvalRequestFor(toolName string, args map[string]any) ApprovalRequest {
	req := ApprovalRequest{ToolName: toolName, Args: args}
	if s, ok := args["reason"].(string); ok && s != "" {
		req.Reason = s
	}
	for _, key := range []string{"path", "file"} {
		if s, ok := args[key].(string); ok && s != "" {
			req.FilesAffected = append(req.FilesAffected, s)
		}
	}
	if list, ok := args["paths"].([]any); ok {
		for _, v := range list {
			if s, ok := v.(string); ok && s != "" {
				req.FilesAffected = append(req.FilesAffected, s)
			}
		}
	}
	return req
}

// emitThought — логирование и стриминг текстовой части ответа модели.
func (a *Agent) emitThought(iteration int, text string) {
	a.deps.Logger.Info("agent thought", "iteration", iteration,
		"text", truncate(text, 2000))
	if a.deps.Callbacks.OnThought != nil {
		a.deps.Callbacks.OnThought(iteration, text)
	}
}

// compactKeepRecent — сколько последних сообщений сохранять при суммаризации.
const compactKeepRecent = 8

// compactHistory автоматически суммаризирует историю при превышении
// MaxContextBytes: сохраняются system + задача пользователя и последние
// compactKeepRecent сообщений, между ними — сообщение-саммари.
// Используется как fallback, когда краткосрочная память (AGENT-MEM-01) не подключена.
func (a *Agent) compactHistory(messages []llm.Message) []llm.Message {
	total := 0
	for _, m := range messages {
		total += len(m.Content)
	}
	if total <= a.cfg.MaxContextBytes || len(messages) <= compactKeepRecent+2 {
		return messages
	}

	heads := messages[:2] // system + исходная задача
	tail := messages[len(messages)-compactKeepRecent:]
	dropped := len(messages) - 2 - compactKeepRecent

	summary := llm.Message{Role: "user", Content: fmt.Sprintf(
		"[Суммаризация истории] Контекст превысил %d байт; пропущено %d промежуточных "+
			"сообщений (вызовы инструментов и результаты). Продолжай работу, опираясь "+
			"на последние события.", a.cfg.MaxContextBytes, dropped)}

	compacted := make([]llm.Message, 0, len(heads)+1+len(tail))
	compacted = append(compacted, heads...)
	compacted = append(compacted, summary)
	return append(compacted, tail...)
}

// saveSession сохраняет полную сессию в .workplace/agent-sessions/{timestamp}.json.
// Пропускается, если WorkDir не задан (например, в unit-тестах).
func (a *Agent) saveSession(result *AgentResult, messages []llm.Message, runErr error) {
	if a.deps.WorkDir == "" {
		return
	}
	dir := filepath.Join(a.deps.WorkDir, ".workplace", "agent-sessions")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		a.deps.Logger.Warn("agent: создание каталога сессий",
			"dir", dir, "error", err.Error())
		return
	}

	errMsg := ""
	if runErr != nil {
		errMsg = runErr.Error()
	}
	rec := SessionRecord{
		Task:             result.Task,
		StartedAt:        time.Now().Add(-result.Duration).UTC(),
		FinishedAt:       time.Now().UTC(),
		DurationMS:       result.Duration.Milliseconds(),
		Model:            a.cfg.Model,
		Iterations:       result.Iterations,
		FinalAnswer:      result.FinalAnswer,
		FilesChanged:     result.FilesChanged,
		Error:            errMsg,
		PromptTokens:     result.PromptTokens,
		CompletionTokens: result.CompletionTokens,
		Messages:         messages,
		Steps:            result.Steps,
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		a.deps.Logger.Warn("agent: сериализация сессии", "error", err.Error())
		return
	}
	name := time.Now().UTC().Format("20060102-150405.000") + ".json"
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		a.deps.Logger.Warn("agent: запись сессии", "path", path, "error", err.Error())
		return
	}
	a.deps.Logger.Info("agent session saved", "path", path)
}

// NewFileLogger создаёт JSON-журнал агента в .workplace/logs/agent.log.
func NewFileLogger(workDir string) (*slog.Logger, error) {
	dir := filepath.Join(workDir, ".workplace", "logs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("agent: создание каталога логов: %w", err)
	}
	f, err := os.OpenFile(filepath.Join(dir, "agent.log"),
		os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, fmt.Errorf("agent: открытие agent.log: %w", err)
	}
	return slog.New(slog.NewJSONHandler(f, &slog.HandlerOptions{})), nil
}

// --- Вспомогательные функции -------------------------------------------------

// attemptCompletionTool — описание встроенного инструмента завершения.
func attemptCompletionTool() llm.Tool {
	return llm.Tool{
		Name:        AttemptCompletionTool,
		Description: "Завершает задачу и возвращает итоговый ответ пользователю. Вызывай, когда задача полностью решена.",
		Parameters: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"result": map[string]interface{}{
					"type":        "string",
					"description": "Итоговый ответ пользователю (что сделано и результат).",
				},
				"summary": map[string]interface{}{
					"type":        "string",
					"description": "Краткое резюме проделанной работы.",
				},
				"files_changed": map[string]interface{}{
					"type":        "array",
					"description": "Изменённые файлы от корня проекта (необязательно).",
				},
			},
		},
	}
}

// completionResult извлекает финальный ответ из аргументов attempt_completion.
func completionResult(args map[string]any) string {
	for _, key := range []string{"result", "summary", "reason", "completion"} {
		if v, ok := args[key].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

// completionFiles извлекает список изменённых файлов из аргументов
// attempt_completion (files_changed: массив строк).
func completionFiles(args map[string]any) []string {
	list, ok := args["files_changed"].([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, v := range list {
		if s, ok := v.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	return out
}

// redactArgs сериализует аргументы инструмента в JSON с маскировкой секретов.
func redactArgs(args map[string]any) string {
	b, err := json.Marshal(args)
	if err != nil {
		return "{}"
	}
	return llm.RedactSecrets(string(b))
}

// truncate обрезает строку по rune-границе.
func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
