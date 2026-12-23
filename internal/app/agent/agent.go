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
}

// AgentDeps — зависимости агента (все через интерфейсы).
type AgentDeps struct {
	LLM       LLMProvider
	Registry  *ToolRegistry
	Logger    *slog.Logger // nil → io.Discard
	Callbacks AgentCallbacks
	// WorkDir — корень проекта: если задан, сессия сохраняется в
	// .workplace/agent-sessions/{timestamp}.json.
	WorkDir string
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
	cfg  AgentConfig
	deps AgentDeps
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
	return &Agent{cfg: cfg, deps: deps}
}

// Run выполняет ReAct-цикл до attempt_completion, текстового финального
// ответа или лимита итераций.
//
// Цикл: системный промпт + задача → ChatWithTools с инструментами реестра
// (+ встроенный attempt_completion) → выполнение tool_call'ов → результаты
// как сообщения role "tool" → повтор. Ошибки инструментов не прерывают цикл:
// они возвращаются модели как негативные observations.
func (a *Agent) Run(ctx context.Context, task string) (*AgentResult, error) {
	start := time.Now()
	result := &AgentResult{Task: task}
	var runErr error

	if err := ctx.Err(); err != nil {
		return result, &UserCancelledError{}
	}

	systemPrompt, err := RenderSystemPrompt(a.cfg.SystemPrompt, PromptVars{
		ProjectName: a.cfg.ProjectName,
		Language:    a.cfg.Language,
	}, a.deps.Registry)
	if err != nil {
		return result, fmt.Errorf("agent: рендеринг системного промпта: %w", err)
	}

	messages := []llm.Message{
		{Role: "system", Content: systemPrompt},
		{Role: "user", Content: task},
	}
	toolsList := append(a.deps.Registry.ToOpenAITools(), attemptCompletionTool())

	a.deps.Logger.Info("agent run started",
		"task", truncate(task, 500), "model", a.cfg.Model,
		"max_iterations", a.cfg.MaxIterations)

	finished := false
	for iteration := 1; iteration <= a.cfg.MaxIterations && runErr == nil; iteration++ {
		// Отмена через context — на границе каждой итерации.
		if err := ctx.Err(); err != nil {
			runErr = &UserCancelledError{}
			break
		}

		messages = a.compactHistory(messages)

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
		result.Iterations = iteration

		// Текстовый ответ без tool_call'ов — финальный ответ модели.
		if len(resp.ToolCalls) == 0 {
			a.emitThought(iteration, resp.Content)
			messages = append(messages, llm.Message{Role: "assistant", Content: resp.Content})
			result.FinalAnswer = resp.Content
			finished = true
			break
		}

		messages = append(messages, llm.Message{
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
				messages = append(messages, llm.Message{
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
			messages = append(messages, llm.Message{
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
		runErr = &MaxIterationsError{Iterations: a.cfg.MaxIterations}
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

// executeTool выполняет один tool_call: поиск в реестре, Execute,
// нормализация ошибки и логирование. Ошибки не паникуют — превращаются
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

	a.deps.Logger.Info("agent tool result",
		"iteration", iteration, "tool", tc.Name,
		"result", truncate(llm.RedactSecrets(tr.Output), 2000))

	if a.deps.Callbacks.OnObservation != nil {
		a.deps.Callbacks.OnObservation(iteration, tr)
	}
	return tr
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
