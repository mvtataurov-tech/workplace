//go:build integration

// Интеграционные тесты AI-агента (AGENT-TEST-01): ядро internal/app/agent
// работает с настоящими git, shell и файловой системой; подменён только
// внешний LLM — httptest-сервер, отвечающий в OpenAI wire-format c
// tool_calls. Служебные вызовы Chat (суммаризация памяти) определяются
// по отсутствию поля tools в запросе.
//
// Запуск: make test-integration
package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/app/agent"
	"github.com/mvtataurov-tech/workplace/internal/app/agent/memory"
	"github.com/mvtataurov-tech/workplace/internal/app/agent/tools"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/shell"
)

// --- Mock LLM с Function Calling ---------------------------------------------

// scriptedCall — один вызов инструмента в сценарии ответа модели.
type scriptedCall struct {
	ID   string
	Name string
	Args map[string]any
}

// scriptedStep — ответ модели на очередной запрос: текст и/или tool_calls.
type scriptedStep struct {
	Content   string
	ToolCalls []scriptedCall
}

// call — короткий конструктор вызова инструмента.
func call(name string, args map[string]any) scriptedCall {
	return scriptedCall{Name: name, Args: args}
}

// completion — шаг attempt_completion с итоговым ответом и списком файлов.
func completion(result string, files ...string) scriptedStep {
	args := map[string]any{"result": result}
	if len(files) > 0 {
		list := make([]any, len(files))
		for i, f := range files {
			list[i] = f
		}
		args["files_changed"] = list
	}
	return scriptedStep{ToolCalls: []scriptedCall{{Name: agent.AttemptCompletionTool, Args: args}}}
}

// agentLLM — фейковый OpenAI-совместимый сервер для тестов агента.
// Запросы с полем tools обслуживаются сценарием steps (по порядку);
// запросы без tools — служебный Chat (суммаризация, извлечение знаний)
// и получают фиксированное саммари.
type agentLLM struct {
	*httptest.Server
	mu        sync.Mutex
	steps     []scriptedStep
	toolIdx   int
	chatCount int
	delay     time.Duration
}

func newAgentLLM(t *testing.T, delay time.Duration, steps ...scriptedStep) *agentLLM {
	t.Helper()
	s := &agentLLM{steps: steps, delay: delay}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model string          `json:"model"`
			Tools json.RawMessage `json:"tools"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		s.mu.Lock()
		isToolReq := len(req.Tools) > 0 && string(req.Tools) != "null"
		var body map[string]any
		if isToolReq {
			idx := s.toolIdx
			s.toolIdx++
			step := scriptedStep{Content: "Готово."}
			if idx < len(s.steps) {
				step = s.steps[idx]
			} else if n := len(s.steps); n > 0 {
				step = s.steps[n-1] // сценарий кончился — повторяем последний шаг
			}
			body = chatCompletionBody(req.Model, step)
		} else {
			s.chatCount++
			body = chatCompletionBody(req.Model, scriptedStep{Content: "Краткое саммари истории сессии."})
		}
		s.mu.Unlock()

		if s.delay > 0 {
			select {
			case <-time.After(s.delay):
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(s.Close)
	return s
}

// chatCompletionBody — тело ответа /v1/chat/completions (непоточный формат).
func chatCompletionBody(model string, step scriptedStep) map[string]any {
	msg := map[string]any{"role": "assistant", "content": step.Content}
	finish := "stop"
	if len(step.ToolCalls) > 0 {
		calls := make([]map[string]any, 0, len(step.ToolCalls))
		for i, tc := range step.ToolCalls {
			args, err := json.Marshal(tc.Args)
			require.NoError(t2(), err) // аргументы всегда сериализуемы (тестовые данные)
			id := tc.ID
			if id == "" {
				id = fmt.Sprintf("call_%d", i+1)
			}
			calls = append(calls, map[string]any{
				"id":   id,
				"type": "function",
				"function": map[string]any{
					"name":      tc.Name,
					"arguments": string(args), // wire-формат: аргументы — JSON-строка
				},
			})
		}
		msg["tool_calls"] = calls
		finish = "tool_calls"
	}
	return map[string]any{
		"id":      "chatcmpl-agent-it",
		"object":  "chat.completion",
		"model":   model,
		"choices": []any{map[string]any{"index": 0, "message": msg, "finish_reason": finish}},
		"usage":   map[string]int{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15},
	}
}

// t2 — обёртка require.NoError вне теста (аргументы scriptedCall).
func t2() *testing.T { return &testing.T{} }

// Calls / ChatCalls — счётчики запросов.
func (s *agentLLM) ToolCalls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.toolIdx
}

func (s *agentLLM) ChatCalls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.chatCount
}

// --- Окружение: проект + реестр инструментов + агент ---------------------------

type agentEnv struct {
	proj   *project
	reg    *agent.ToolRegistry
	srv    *agentLLM
	client *llm.LLMClient
}

// newAgentEnv создаёт git-проект, mock LLM и агента с настоящим набором
// инструментов: file_read/file_write/think/git_commit/shell_exec.
func newAgentEnv(t *testing.T, steps ...scriptedStep) *agentEnv {
	t.Helper()
	p := newProject(t)
	srv := newAgentLLM(t, 0, steps...)
	client := llm.NewLLMClient(llm.Config{
		Endpoint: srv.URL + "/v1",
		APIKey:   "test-key",
		Model:    "agent-model",
		Retry:    fastRetry(2),
	})

	reg := agent.NewToolRegistry()
	runner := shell.NewShellRunner(shell.WithTimeout(30 * time.Second))
	require.NoError(t, tools.RegisterAll(reg,
		tools.NewFileWriteTool(p.Dir),
		tools.NewFileReadTool(p.Dir),
		tools.NewThinkTool(),
		tools.NewGitCommitTool(p.Dir, runner, p.Git),
		tools.NewShellExecTool(p.Dir, runner),
	))
	return &agentEnv{proj: p, reg: reg, srv: srv, client: client}
}

// run запускает агента; cfgMut/depsMut позволяют подкрутить конфигурацию
// и зависимости (политика безопасности, память, approval-колбэк).
func (e *agentEnv) run(t *testing.T, task string,
	cfgMut func(*agent.AgentConfig), depsMut func(*agent.AgentDeps)) (*agent.AgentResult, error) {
	t.Helper()
	cfg := agent.AgentConfig{Model: "agent-model", MaxIterations: 20}
	if cfgMut != nil {
		cfgMut(&cfg)
	}
	deps := agent.AgentDeps{
		LLM:       e.client,
		Registry:  e.reg,
		WorkDir:   e.proj.Dir,
		SessionID: "integration-test",
	}
	if depsMut != nil {
		depsMut(&deps)
	}
	a := agent.NewAgent(cfg, deps)
	return a.Run(context.Background(), task)
}

// sessionFiles — сохранённые JSON-сессии в .workplace/agent-sessions.
func sessionFiles(t *testing.T, dir string) []string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(dir, ".workplace", "agent-sessions", "*.json"))
	require.NoError(t, err)
	return matches
}

// stepTools — имена инструментов по шагам результата (без attempt_completion).
func stepTools(res *agent.AgentResult) []string {
	out := make([]string, 0, len(res.Steps))
	for _, s := range res.Steps {
		out = append(out, s.Tool)
	}
	return out
}

// --- Сценарии ------------------------------------------------------------------

// TestAgent_SimpleFileCreation — агент создаёт файл по запросу: file_write →
// attempt_completion. Проверяются содержимое файла, итоговый ответ,
// FilesChanged, журнал шагов, сохранение сессии и JSON-лог агента.
func TestAgent_SimpleFileCreation(t *testing.T) {
	env := newAgentEnv(t,
		scriptedStep{ToolCalls: []scriptedCall{
			call("file_write", map[string]any{"path": "hello.txt", "content": "Hello, агент!"}),
		}},
		completion("Файл hello.txt создан.", "hello.txt"),
	)

	logger, err := agent.NewFileLogger(env.proj.Dir)
	require.NoError(t, err)

	res, err := env.run(t, "Создай файл hello.txt с приветствием", nil,
		func(d *agent.AgentDeps) { d.Logger = logger })
	require.NoError(t, err)

	// Итоговый ответ и изменённые файлы.
	require.Equal(t, "Файл hello.txt создан.", res.FinalAnswer)
	require.Equal(t, []string{"hello.txt"}, res.FilesChanged)
	require.Positive(t, res.TotalTokens)

	// Файл реально создан на диске.
	data, err := os.ReadFile(filepath.Join(env.proj.Dir, "hello.txt"))
	require.NoError(t, err)
	require.Equal(t, "Hello, агент!", string(data))

	// Журнал шагов: один file_write.
	require.Len(t, res.Steps, 1)
	require.Equal(t, "file_write", res.Steps[0].Tool)
	require.False(t, res.Steps[0].IsError)

	// Сессия сохранена на диск.
	sessions := sessionFiles(t, env.proj.Dir)
	require.Len(t, sessions, 1)
	rec, err := os.ReadFile(sessions[0])
	require.NoError(t, err)
	require.Contains(t, string(rec), "Создай файл hello.txt")

	// JSON-лог содержит старт и завершение прогона.
	logData, err := os.ReadFile(filepath.Join(env.proj.Dir, ".workplace", "logs", "agent.log"))
	require.NoError(t, err)
	require.Contains(t, string(logData), "agent run started")
	require.Contains(t, string(logData), "agent run finished")
}

// TestAgent_CodeRefactoring — агент читает существующий код, переписывает его
// и коммитит: file_read → file_write → git_commit → attempt_completion.
func TestAgent_CodeRefactoring(t *testing.T) {
	env := newAgentEnv(t,
		scriptedStep{ToolCalls: []scriptedCall{
			call("file_read", map[string]any{"path": "math.go"}),
		}},
		scriptedStep{ToolCalls: []scriptedCall{
			call("file_write", map[string]any{
				"path": "math.go",
				"content": "package calc\n\n" +
					"// Sum возвращает сумму элементов.\n" +
					"func Sum(xs []int) int {\n\ttotal := 0\n\tfor _, v := range xs {\n\t\ttotal += v\n\t}\n\treturn total\n}\n",
			}),
		}},
		scriptedStep{ToolCalls: []scriptedCall{
			call("git_commit", map[string]any{
				"message": "refactor(math): цикл через range",
				"files":   []any{"math.go"},
			}),
		}},
		completion("Sum переписан на range.", "math.go"),
	)

	// Исходный код с классическим for i := 0; i < len(xs); i++ — в репозитории.
	oldSrc := "package calc\n\nfunc Sum(xs []int) int {\n\ttotal := 0\n" +
		"\tfor i := 0; i < len(xs); i++ {\n\t\ttotal += xs[i]\n\t}\n\treturn total\n}\n"
	require.NoError(t, os.WriteFile(filepath.Join(env.proj.Dir, "math.go"), []byte(oldSrc), 0o644))
	require.NoError(t, env.proj.Git.Commit("feat: math", []string{"math.go"}))

	res, err := env.run(t, "Отрефактори Sum в math.go: цикл через range", nil, nil)
	require.NoError(t, err)

	// Порядок инструментов соблюдён.
	require.Equal(t, []string{"file_read", "file_write", "git_commit"}, stepTools(res))

	// Файл переписан на диске.
	data, err := os.ReadFile(filepath.Join(env.proj.Dir, "math.go"))
	require.NoError(t, err)
	require.Contains(t, string(data), "range xs")
	require.NotContains(t, string(data), "i < len(xs)")

	// Коммит создан настоящим git.
	subjects := commitSubjects(t, env.proj.Dir)
	require.Len(t, subjects, 2)
	require.Equal(t, "refactor(math): цикл через range", subjects[1])
}

// TestAgent_BugFixing — агент читает ошибку из вывода команды (настоящий shell),
// находит баг и исправляет файл: shell_exec → file_write → attempt_completion.
func TestAgent_BugFixing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell_exec-сценарий рассчитан на POSIX shell")
	}
	env := newAgentEnv(t,
		scriptedStep{ToolCalls: []scriptedCall{
			call("shell_exec", map[string]any{"command": "cat calc.go"}),
		}},
		scriptedStep{ToolCalls: []scriptedCall{
			call("file_write", map[string]any{
				"path": "calc.go",
				"content": "package calc\n\n" +
					"// Sum возвращает сумму элементов (пустой срез → 0).\n" +
					"func Sum(xs []int) int {\n\ttotal := 0\n\tfor _, v := range xs {\n\t\ttotal += v\n\t}\n\treturn total\n}\n",
			}),
		}},
		completion("Баг исправлен: total инициализируется нулём.", "calc.go"),
	)

	// Багованный файл: total стартует с 1 — Sum([]) == 1 вместо 0.
	buggy := "package calc\n\nfunc Sum(xs []int) int {\n\ttotal := 1 // BUG: должно быть 0\n" +
		"\tfor _, v := range xs {\n\t\ttotal += v\n\t}\n\treturn total\n}\n"
	require.NoError(t, os.WriteFile(filepath.Join(env.proj.Dir, "calc.go"), []byte(buggy), 0o644))
	require.NoError(t, env.proj.Git.Commit("feat: calc", []string{"calc.go"}))

	res, err := env.run(t, "Исправь баг в calc.go: Sum([]) возвращает 1",
		func(c *agent.AgentConfig) {
			// shell_exec — риск high; в тесте автоподтверждаем до high.
			c.Security = agent.SecurityPolicy{AutoApproveRisk: agent.RiskHigh}
		},
		func(d *agent.AgentDeps) {
			pol := c2()
			_ = pol
		})
	require.NoError(t, err)

	// Агент прочитал файл настоящей shell-командой.
	require.Equal(t, []string{"shell_exec", "file_write"}, stepTools(res))
	require.Contains(t, res.Steps[0].Result, "BUG")
	require.False(t, res.Steps[0].IsError)

	// Баг исправлен на диске.
	data, err := os.ReadFile(filepath.Join(env.proj.Dir, "calc.go"))
	require.NoError(t, err)
	require.NotContains(t, string(data), "BUG")
}

func c2() agent.SecurityPolicy { return agent.DefaultSecurityPolicy() }

// TestAgent_TestGeneration — агент читает функцию и пишет для неё тесты:
// file_read → file_write (тест) → git_commit → attempt_completion.
func TestAgent_TestGeneration(t *testing.T) {
	env := newAgentEnv(t,
		scriptedStep{ToolCalls: []scriptedCall{
			call("file_read", map[string]any{"path": "calc.go"}),
		}},
		scriptedStep{ToolCalls: []scriptedCall{
			call("file_write", map[string]any{
				"path": "calc_test.go",
				"content": "package calc\n\nimport \"testing\"\n\n" +
					"func TestAdd(t *testing.T) {\n\tif got := Add(2, 3); got != 5 {\n\t\tt.Fatalf(\"Add(2,3) = %d, хотят 5\", got)\n\t}\n}\n",
			}),
		}},
		scriptedStep{ToolCalls: []scriptedCall{
			call("git_commit", map[string]any{
				"message": "test(calc): тесты для Add",
				"files":   []any{"calc_test.go"},
			}),
		}},
		completion("Тесты для Add написаны и закоммичены.", "calc_test.go"),
	)

	src := "package calc\n\n// Add складывает два числа.\nfunc Add(a, b int) int { return a + b }\n"
	require.NoError(t, os.WriteFile(filepath.Join(env.proj.Dir, "calc.go"), []byte(src), 0o644))
	require.NoError(t, env.proj.Git.Commit("feat: calc", []string{"calc.go"}))

	res, err := env.run(t, "Напиши тесты для Add в calc.go", nil, nil)
	require.NoError(t, err)

	require.Equal(t, []string{"file_read", "file_write", "git_commit"}, stepTools(res))

	// Тест-файл создан и под версионным контролем.
	data, err := os.ReadFile(filepath.Join(env.proj.Dir, "calc_test.go"))
	require.NoError(t, err)
	require.Contains(t, string(data), "func TestAdd")
	require.Contains(t, trackedFiles(t, env.proj.Dir), "calc_test.go")
}

// TestAgent_MultiStepTask — задача из 5+ шагов: think → два file_write →
// git_commit → think → attempt_completion. Проверяются все шаги, итерации
// и коммит.
func TestAgent_MultiStepTask(t *testing.T) {
	env := newAgentEnv(t,
		scriptedStep{ToolCalls: []scriptedCall{
			call("think", map[string]any{"thought": "План: создать два файла и закоммитить."}),
		}},
		scriptedStep{ToolCalls: []scriptedCall{
			call("file_write", map[string]any{"path": "a.txt", "content": "файл A"}),
		}},
		scriptedStep{ToolCalls: []scriptedCall{
			call("file_write", map[string]any{"path": "b.txt", "content": "файл B"}),
		}},
		scriptedStep{ToolCalls: []scriptedCall{
			call("git_commit", map[string]any{
				"message": "feat: два файла",
				"files":   []any{"a.txt", "b.txt"},
			}),
		}},
		scriptedStep{ToolCalls: []scriptedCall{
			call("think", map[string]any{"thought": "Всё готово, завершаю задачу."}),
		}},
		completion("Созданы a.txt и b.txt, коммит сделан.", "a.txt", "b.txt"),
	)

	res, err := env.run(t, "Создай a.txt и b.txt и закоммить их", nil, nil)
	require.NoError(t, err)

	// 5 инструментов + завершающая итерация.
	require.Equal(t,
		[]string{"think", "file_write", "file_write", "git_commit", "think"},
		stepTools(res))
	require.GreaterOrEqual(t, len(res.Steps), 5)
	require.Equal(t, 6, res.Iterations)

	// Файлы на диске и в git.
	for _, name := range []string{"a.txt", "b.txt"} {
		_, err := os.Stat(filepath.Join(env.proj.Dir, name))
		require.NoError(t, err, name)
	}
	require.Contains(t, trackedFiles(t, env.proj.Dir), "a.txt")
	subjects := commitSubjects(t, env.proj.Dir)
	require.Equal(t, "feat: два файла", subjects[len(subjects)-1])

	// История диалога содержит tool-сообщения с результатами.
	toolMsgs := 0
	for _, m := range res.Messages {
		if m.Role == "tool" && m.ToolCallID != "" {
			toolMsgs++
		}
	}
	require.GreaterOrEqual(t, toolMsgs, 5)
}

// TestAgent_UserApproval — рискованная операция (shell_exec, риск high при
// auto_approve_risk=moderate) запрашивает подтверждение: Approve и Reject.
func TestAgent_UserApproval(t *testing.T) {
	newEnv := func(subtest *testing.T, steps ...scriptedStep) (*agentEnv, *recorder) {
		env := newAgentEnv(subtest, steps...)
		rec := &recorder{}
		return env, rec
	}

	t.Run("approved", func(t *testing.T) {
		env, rec := newEnv(t,
			scriptedStep{ToolCalls: []scriptedCall{
				call("shell_exec", map[string]any{"command": "echo ok"}),
			}},
			completion("Готово."),
		)

		res, err := env.run(t, "Выполни echo ok",
			func(c *agent.AgentConfig) {
				c.Security = agent.SecurityPolicy{AutoApproveRisk: agent.RiskModerate}
			},
			func(d *agent.AgentDeps) {
				d.Approval = func(ctx context.Context, req agent.ApprovalRequest) (bool, error) {
					rec.record(req)
					return true, nil
				}
			})
		require.NoError(t, err)

		// Callback вызван один раз для shell_exec риска high.
		reqs := rec.requests()
		require.Len(t, reqs, 1)
		require.Equal(t, "shell_exec", reqs[0].ToolName)
		require.Equal(t, agent.RiskHigh, reqs[0].Risk)

		// Операция выполнена (не отклонена).
		require.Len(t, res.Steps, 1)
		require.False(t, res.Steps[0].IsError)
	})

	t.Run("rejected", func(t *testing.T) {
		env, rec := newEnv(t,
			scriptedStep{ToolCalls: []scriptedCall{
				call("shell_exec", map[string]any{"command": "echo ok"}),
			}},
			completion("Пользователь отклонил операцию."),
		)

		res, err := env.run(t, "Выполни echo ok",
			func(c *agent.AgentConfig) {
				c.Security = agent.SecurityPolicy{AutoApproveRisk: agent.RiskModerate}
			},
			func(d *agent.AgentDeps) {
				d.Approval = func(ctx context.Context, req agent.ApprovalRequest) (bool, error) {
					rec.record(req)
					return false, nil
				}
			})
		require.NoError(t, err)

		// Отклонение — негативный observation; агент завершился сообщением модели.
		require.Len(t, rec.requests(), 1)
		require.Len(t, res.Steps, 1)
		require.True(t, res.Steps[0].IsError)
		require.Contains(t, res.FinalAnswer, "отклонил")
	})
}

// recorder — потокобезопасный сборник approval-запросов.
type recorder struct {
	mu   sync.Mutex
	reqs []agent.ApprovalRequest
}

func (r *recorder) record(req agent.ApprovalRequest) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reqs = append(r.reqs, req)
}

func (r *recorder) requests() []agent.ApprovalRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]agent.ApprovalRequest(nil), r.reqs...)
}

// TestAgent_ContextOverflow — длинная задача с малым бюджетом краткосрочной
// памяти: история суммаризируется через служебный Chat, агент продолжает
// работу и корректно завершается.
func TestAgent_ContextOverflow(t *testing.T) {
	var steps []scriptedStep
	for i := 1; i <= 6; i++ {
		steps = append(steps, scriptedStep{ToolCalls: []scriptedCall{
			call("file_write", map[string]any{
				"path":    fmt.Sprintf("part%d.txt", i),
				"content": strings.Repeat(fmt.Sprintf("часть %d ", i), 100),
			}),
		}})
	}
	steps = append(steps, completion("Все части записаны."))

	env := newAgentEnv(t, steps...)

	stmCfg := memory.ShortTermConfig{
		MaxTokens:          60, // маленький бюджет — суммаризация почти сразу
		KeepLastMessages:   2,
		SummarizeThreshold: 0.5,
	}

	res, err := env.run(t, "Запиши шесть частей большого документа", nil,
		func(d *agent.AgentDeps) {
			d.ShortTerm = memory.NewShortTermMemory(stmCfg, env.client)
		})
	require.NoError(t, err)

	// Суммаризация действительно вызывалась (служебный Chat без tools).
	require.Positive(t, env.srv.ChatCalls())

	// В истории появился блок саммари вместо старых сообщений.
	found := false
	for _, m := range res.Messages {
		if strings.Contains(m.Content, "[Суммаризация истории сессии]") {
			found = true
			break
		}
	}
	require.True(t, found, "в истории нет суммаризированного блока")

	// Все шесть файлов записаны несмотря на компакцию контекста.
	for i := 1; i <= 6; i++ {
		_, err := os.Stat(filepath.Join(env.proj.Dir, fmt.Sprintf("part%d.txt", i)))
		require.NoError(t, err)
	}
	require.Equal(t, "Все части записаны.", res.FinalAnswer)
}
