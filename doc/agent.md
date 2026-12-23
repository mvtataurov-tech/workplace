# Ядро AI-агента (`internal/app/agent`)

Ядро AI-агента: интерфейс инструмента, реестр инструментов и базовый
ReAct-цикл (reason → act → observe) поверх существующего `llm.LLMProvider`
с Function Calling.

## Архитектура

```
domain → app/agent → infrastructure/{llm, shell} → ui/web
```

Все зависимости — через узкие интерфейсы:

| Зависимость        | Интерфейс            | Реализация                     |
|--------------------|----------------------|--------------------------------|
| LLM                | `agent.LLMProvider`  | `llm.Client` (ChatWithTools)   |
| Shell-команды      | `tools.ShellExecutor`| `shell.Runner`                 |
| Подтверждение      | `AgentCallbacks.ConfirmUser` | TUI/Web UI              |

```
internal/app/agent/
├── agent.go    — Agent, Run (ReAct-цикл), сессии, журнал
├── tool.go     — Tool interface, ToolResult, Schema, ToolRegistry
├── tools/      — file_read, file_write, file_list, file_search,
│                 shell_exec, ask_user
├── prompt.go   — системный промпт (шаблон с подстановками)
├── errors.go   — типизированные ошибки (errors.Is / errors.As)
└── config.go   — AgentConfig + загрузка из config.yaml
```

## Инструмент (AGENT-01)

```go
type Tool interface {
    Name() string                                        // snake_case, уникально
    Description() string                                 // описание для LLM
    Parameters() agent.Schema                            // JSON Schema аргументов
    Execute(ctx context.Context, args map[string]any) (*agent.ToolResult, error)
}
```

**Контракт ошибок Execute:**
- предметные ошибки (файл не найден, совпадений нет) → `ToolResult{IsError: true}`;
- сбои инструмента и битые аргументы → Go-ошибка.

В обоих случаях агент формирует observation для LLM и **продолжает цикл** —
ошибка инструмента никогда его не прерывает.

## Реестр (AGENT-02)

```go
reg := agent.NewToolRegistry()
_ = reg.Register(tools.NewFileReadTool(root))
_ = reg.Register(tools.NewFileWriteTool(root))
_ = reg.Register(tools.NewAskUserTool(confirmFn))

tool, ok := reg.Get("file_read")   // поиск по имени
list := reg.List()                  // сортировка по имени
openaiTools := reg.ToOpenAITools()  // []llm.Tool для Function Calling
```

Валидация при `Register`: имя snake_case (`^[a-z][a-z0-9_]*$`), уникальность,
отсутствие пересечений с зарезервированными именами (`attempt_completion`).
Ошибки: `ErrInvalidToolName`, `ErrDuplicateTool`.

## Базовые инструменты (AGENT-03…08)

| Инструмент      | Аргументы                          | Описание                                   |
|-----------------|------------------------------------|--------------------------------------------|
| `file_read`     | path, offset?, limit?              | Чтение файла, лимит 100 KB, срез по строкам |
| `file_write`    | path, content                      | Запись с созданием каталогов               |
| `file_list`     | dir?, pattern?                     | Рекурсивный список (WalkDir), glob-фильтр  |
| `file_search`   | pattern, path?                     | `grep -rn` через ShellExecutor             |
| `shell_exec`    | command, workdir?, timeout?        | Выполнение через ShellRunner, таймаут 60 с |
| `ask_user`      | question                           | Блокирующий запрос подтверждения (callback) |

Все файловые инструменты защищены от path traversal через `tools.SafeJoin`:
результат обязан находиться внутри корня проекта.

## Агент и ReAct-цикл (AGENT-09, AGENT-10)

```go
reg := agent.NewToolRegistry()
for _, tool := range []agent.Tool{
    tools.NewFileReadTool(root),
    tools.NewFileWriteTool(root),
    tools.NewFileListTool(root),
    tools.NewSearchTool(root, shellRunner),
    tools.NewShellExecTool(root, shellRunner),
    tools.NewAskUserTool(callbacks.ConfirmUser),
} {
    if err := reg.Register(tool); err != nil {
        return err
    }
}

logger, _ := agent.NewFileLogger(root) // .workplace/logs/agent.log (JSON)

a := agent.NewAgent(
    agent.AgentConfig{
        Model:         "qwen2.5-coder:32b",
        MaxIterations: 20, // по умолчанию
    },
    agent.AgentDeps{
        LLM:      llmClient, // удовлетворяет agent.LLMProvider
        Registry: reg,
        Logger:   logger,
        WorkDir:  root,      // сессии в .workplace/agent-sessions/
        Callbacks: agent.AgentCallbacks{
            OnThought:     func(i int, text string) { /* стриминг в UI */ },
            OnStepStart:   func(i int, name string, args map[string]any) {},
            OnObservation: func(i int, res *agent.ToolResult) {},
            ConfirmUser:   confirmFromUI,
        },
    },
)

result, err := a.Run(ctx, "Добавь README в пакет auth")
if errors.Is(err, agent.ErrMaxIterationsReached) {
    // лимит шагов исчерпан — result.Steps содержит всю картину
}
```

Цикл каждой итерации:
1. Проверка отмены (`ctx.Done()` → `ErrUserCancelled`).
2. Суммаризация истории при превышении `MaxContextBytes`.
3. `ChatWithTools(messages, registry.ToOpenAITools() + attempt_completion)`.
4. Текстовый ответ без tool_call'ов → финальный ответ (стримится в `OnThought`).
5. Tool calls → Execute → результаты как сообщения `role: "tool"` → повтор.
6. `attempt_completion(result)` → возврат `AgentResult`.
7. Лимит итераций исчерпан → `ErrMaxIterationsReached`.

## Системный промпт (AGENT-11)

Шаблон поддерживает подстановки `{{project_name}}`, `{{current_date}}`,
`{{language}}` и `{{tool_list}}` (список инструментов строится автоматически
из реестра). Свой шаблон — через `AgentConfig.SystemPrompt`.

## Ошибки (AGENT-12)

Sentinel + структура: `errors.Is` по sentinel, `errors.As` за контекстом.

| Sentinel                | Структура               | Когда                                  |
|-------------------------|-------------------------|----------------------------------------|
| `ErrMaxIterationsReached` | `*MaxIterationsError`  | Лимит шагов исчерпан                   |
| `ErrToolNotFound`         | `*ToolNotFoundError`   | Модель вызвала неизвестный инструмент  |
| `ErrToolExecutionFailed`  | `*ToolExecutionError`  | Execute вернул Go-ошибку               |
| `ErrContextTooLarge`      | `*ContextTooLargeError`| История превысила лимит контекста      |
| `ErrUserCancelled`        | `*UserCancelledError`  | Отмена пользователем / ctx             |

```go
var notFound *agent.ToolNotFoundError
if errors.As(err, &notFound) {
    log.Printf("модель вызвала неизвестный инструмент: %s", notFound.Name)
}
```

## Логирование и сессии (AGENT-13)

- `agent.NewFileLogger(workDir)` — JSON-журнал `.workplace/logs/agent.log`;
  каждый шаг: iteration, tool, args, result, duration.
- Аргументы и результаты маскируются через `llm.RedactSecrets`
  (API-ключи, Bearer-токены, креды в URL).
- Полная сессия сохраняется в `.workplace/agent-sessions/{timestamp}.json`
  (задача, сообщения, шаги, токены) при заданном `AgentDeps.WorkDir`.

## Конфигурация

Секция `agent` в `config.yaml`:

```yaml
agent:
  model: qwen2.5-coder:32b
  max_iterations: 20
  max_tokens_per_step: 4000
  temperature: 0.2
  language: ru
```

Загрузка: `agent.LoadAgentConfig("configs/config.yaml")` — пустые поля
заполняются значениями по умолчанию.

## Тесты

```bash
go test ./internal/app/agent/... -v
```

- ReAct-цикл тестируется на `mocks.MockLLMProvider` (без реальных API-вызовов):
  простой запуск, цепочка tool_call'ов, лимит итераций, отмена контекста,
  ошибки инструментов не прерывают цикл.
- Инструменты (`internal/app/agent/tools`) тестируются независимо:
  временные каталоги + fake ShellExecutor; path traversal проверяется отдельно.
