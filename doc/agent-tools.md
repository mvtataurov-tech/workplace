# Продвинутые инструменты AI-агента

Пакет `internal/app/agent/tools` расширяет базовый набор инструментов ядра агента
(см. [agent.md](agent.md), PR #39) инструментами, интегрированными с существующей
инфраструктурой workplace: ShellRunner, GitManager, FileStore, ContextBuilder,
TaskService и MCP-клиентом.

## Обзор

| ID | Инструмент | Файл | Инфраструктура |
|----|-----------|------|----------------|
| AGENT-SHELL-01 | `shell_exec` | `shell_exec.go` | `shell.ErrorShellRunner.StreamEx` |
| AGENT-GIT-01 | `git_status` | `git_status.go` | git CLI (`status --porcelain`) |
| AGENT-GIT-02 | `git_diff` | `git_diff.go` | git CLI (`diff`) |
| AGENT-GIT-03 | `git_commit` | `git_commit.go` | `git.GitManager.Commit` + `rev-parse HEAD` |
| AGENT-GIT-04 | `git_log` | `git_log.go` | git CLI (`log --oneline`) |
| AGENT-CTX-01 | `context_get` | `context_get.go` | `app.ContextBuilder` (лимит 8000 токенов) |
| AGENT-ART-01 | `artifact_list` | `artifact_list.go` | `storage.FileStore.ListByStage` |
| AGENT-ART-02 | `artifact_read` | `artifact_read.go` | `storage.FileStore.Load` |
| AGENT-ART-03 | `artifact_write` | `artifact_write.go` | `storage.FileStore.Save` + `domain.ParseArtifactType` |
| AGENT-TASK-01 | `task_tree` | `task_tree.go` | `app.TaskService.Tree` |
| AGENT-TASK-02 | `task_create_story` | `task_create_story.go` | `app.TaskService.CreateStory` |
| AGENT-TASK-03 | `task_sync` | `task_sync.go` | `app.TaskService.SyncStatuses` |
| AGENT-MCP-01 | `mcp_call` | `mcp_call.go` | `mcp.Gateway.CallTool` + whitelist серверов |
| AGENT-COMP-01 | `attempt_completion` | `attempt_completion.go` | встроенный инструмент ядра + `CompletionState` |
| AGENT-THINK-01 | `think` | `think.go` | — (пустой результат для LLM) |
| AGENT-TOOLS-01 | конвертация в OpenAI tools | `schema.go`, `toolset.go` | `ToolRegistry.ToOpenAITools` + `SchemaFromStruct` |
| AGENT-SEC-01 | безопасность | все файлы | `SafeJoin`, whitelist'ы, маскировка секретов |

Все зависимости — через **узкие интерфейсы** app-слоя (`StreamShellRunner`,
`GitCommitter`, `ArtifactStoreAPI`, `ContextBuilderAPI`, `TaskServiceAPI`,
`MCPCaller`), которые удовлетворяются существующими реализациями без дублирования кода
(compile-time проверки `var _ ... = (*реализация)(nil)`).

## Сборка набора инструментов

```go
runner := shell.NewShellRunner()          // *shell.Runner: Run + StreamEx
gitMgr := git.NewGitManager(projectDir)   // GitManager
store := storage.NewFileStore("")         // .workplace/
builder := app.NewContextBuilder(store)
tasks, _ := app.InitTaskStore("")
taskSvc := app.NewTaskService(tasks, gitMgr)
registry, _ := mcp.LoadRegistry(".workplace/config.yaml")
gw, _ := registry.Gateway()

agentCfg, _ := agent.LoadAgentConfig(".workplace/config.yaml")

toolset := tools.NewAdvancedTools(tools.AdvancedDeps{
    RootDir:           projectDir,
    Shell:             runner,            // shell_exec (стриминг)
    GitCLI:            runner,            // git_status/diff/log
    Git:               gitMgr,            // git_commit
    Artifacts:         store,             // artifact_*
    ContextBuilder:    builder,           // context_get
    Tasks:             taskSvc,           // task_*
    MCP:               gw,                // mcp_call (nil — инструмент не включается)
    AllowedCommands:   agentCfg.AllowedCommands,
    AllowedMCPServers: agentCfg.AllowedMCPServers,
})

reg := agent.NewToolRegistry()
_ = tools.RegisterAll(reg, toolset...)   // attempt_completion пропускается (reserved)

ag := agent.NewAgent(*agentCfg, agent.AgentDeps{LLM: provider, Registry: reg, WorkDir: projectDir})
result, err := ag.Run(ctx, "Реализуй историю story_login")
// result.FinalAnswer   — summary из attempt_completion
// result.FilesChanged  — список изменённых файлов
```

`NewAdvancedTools` включает только те инструменты, для которых задана зависимость:
nil-компонент → его инструменты просто отсутствуют в наборе.

## Конфигурация (config.yaml)

```yaml
agent:
  model: qwen3-coder
  max_iterations: 20
  allowed_commands:        # whitelist shell_exec; пусто — разрешены все
    - git
    - go
    - ls
    - cat
  allowed_mcp_servers:     # whitelist mcp_call; пусто — все настроенные серверы
    - gateway
```

## Инструменты

### shell_exec (AGENT-SHELL-01)

Выполняет команду через `ShellRunner.StreamEx`: stdout и stderr стримятся
раздельно, ошибка завершения — отдельным каналом; отмена через `ctx` убивает процесс.

```json
{"command": "go test ./internal/... -count=1", "workdir": ".", "timeout": 120}
```

- **Лимит вывода**: 100 КБ на поток; при превышении — пометка `[output truncated]`
  (каналы вычитываются до конца, чтобы не заблокировать `cmd.Wait()`);
- **Возвращает**: stdout, секцию `[stderr]`, метаданные `exit_code`, `duration_ms`, `truncated`;
- **Ошибки**: `CommandNotFoundError` → понятное сообщение для LLM («команда не найдена…
  проверь `command -v`»); таймаут и отмена — отдельные заметки;
- **Whitelist** (`AllowedCommands`): проверяется **каждый сегмент** команды
  (разделители `|`, `&`, `;`, подстановки) — инъекция вида `ls; rm -rf /` не обходит проверку.

### git_status / git_diff / git_commit / git_log (AGENT-GIT-01…04)

```json
{"tool": "git_status"}                                  // список изменённых файлов
{"tool": "git_diff", "path": "internal/app/x.go"}      // diff файла (опционально)
{"tool": "git_commit", "message": "feat: ...", "files": ["a.go"]}
{"tool": "git_log", "n": 5}                            // последние N коммитов
```

- Все операции выполняются в рабочем каталоге проекта (`RootDir`);
- `git_commit` идёт через `GitManager.Commit` (проверки репозитория, MERGING,
  «нечего коммитить»), хеш возвращается через `rev-parse HEAD`;
- **Валидация**: пустой `message` → ошибка; файлы проверяются через `SafeJoin`
  + `os.Stat` (несуществующие и выходящие за корень → ошибка до коммита);
- Пути в git-командах экранируются (`--` + одинарные кавычки) — инъекции невозможны.

### context_get (AGENT-CTX-01)

```json
{"stage": "requirements"}          // контекст этапа
{"story_id": "story_login"}        // контекст реализации истории
```

Возвращает собранный промпт с артефактами (`BuildForStage` / `BuildForStory`,
лимит 8000 токенов — как у `ContextBuilder`). Полезно, когда агенту нужно понять
требования и архитектуру перед написанием кода.

### artifact_list / artifact_read / artifact_write (AGENT-ART-01…03)

```json
{"tool": "artifact_list", "stage": "stories"}   // stage опционален — все этапы
{"tool": "artifact_read", "id": "epic_001"}
{"tool": "artifact_write", "type": "story", "title": "Логин", "content": "# ..."}
```

- Тип валидируется через `domain.ParseArtifactType` (регистронезависимо);
- ID автогенерируется как `{type}_{timestamp}`, если не указан;
- **Path traversal**: идентификатор обязан соответствовать `^[a-z0-9][a-z0-9_-]*$`
  (разделители путей и точки запрещены) — сверх `sanitizeID` самого FileStore.

### task_tree / task_create_story / task_sync (AGENT-TASK-01…03)

```json
{"tool": "task_tree"}
{"tool": "task_create_story", "feature_id": "feature_auth", "title": "Логин по паролю"}
{"tool": "task_sync"}
```

Возвращают структурированный JSON для удобства парсинга LLM:

```json
// task_tree
{"epic_id": "epic_001", "features": [{"id": "feature_auth", "status": "in_progress",
  "stories": [{"id": "story_login", "branch": "feature/story_login"}]}]}

// task_create_story — ID генерируется слагом из заголовка, ветку создаёт TaskService
{"id": "story_логин_слаг", "branch": "feature/story_..."}

// task_sync
{"changed": ["story_login"]}   // при частичном сбое добавляется "warnings"
```

### mcp_call (AGENT-MCP-01)

```json
{"server": "gateway", "tool": "jira_search", "args": {"query": "WP-42"}}
```

- Вызов идёт через `mcp.Gateway.CallTool` (JSON-RPC 2.0 / Streamable HTTP);
- **Whitelist серверов** (`AllowedMCPServers` из config.yaml): сервер вне списка
  → ошибка до обращения к транспорту;
- Сервер недоступен → понятное сообщение («MCP-сервер %q недоступен…»);
- `isError` инструмента шлюза возвращается как негативный observation.

### attempt_completion (AGENT-COMP-01)

```json
{"summary": "Реализован shell_exec и тесты", "files_changed": ["internal/app/agent/tools/shell_exec.go"]}
```

Имя зарезервировано ядром агента: ReAct-цикл интерпретирует вызов как финальный ответ.
Инструмент даёт типизированную схему параметров и потокобезопасное `CompletionState`,
из которого агент/UI достаёт результат для `AgentResult` (`FinalAnswer`, `FilesChanged`).

### think (AGENT-THINK-01)

```json
{"thought": "Сначала git status, потом прочитаю требования, затем правлю код."}
```

Позволяет агенту явно рассуждать перед действием; возвращает «Принято» —
длинная цепочка размышлений фиксируется шагом без побочных эффектов.

## Конвертация в OpenAI tools (AGENT-TOOLS-01)

Каждый инструмент реализует `agent.Tool` и автоматически конвертируется реестром
в формат Function Calling (`ToolRegistry.ToOpenAITools` → `llm.Tool`).
Дополнительно доступен `tools.SchemaFromStruct` — генерация JSON Schema из
Go-структуры параметров через reflect:

```go
type myParams struct {
    Command string   `json:"command" jsonschema:"required,description=Shell-команда"`
    Timeout int      `json:"timeout,omitempty"`
    Files   []string `json:"files,omitempty"`
}

schema := tools.SchemaFromStruct(myParams{})
// {type: object,
//  properties: {command: {type: string, description: ...}, timeout: {type: integer}, files: {type: array}},
//  required: [command]}
```

Поддерживаемые опции тега `jsonschema`: `required`, `description=...`, `enum=a|b|c`.

## Безопасность (AGENT-SEC-01)

| Механизм | Где |
|----------|-----|
| `SafeJoin` — путь обязан лежать внутри корня проекта | shell_exec (workdir), git_diff (path), git_commit (files) |
| Whitelist команд по всем сегментам (`\|`, `&`, `;`, подстановки) | shell_exec |
| Валидация message + существование файлов до коммита; `--` и shq-экранирование путей | git_commit, git_diff |
| Regex-валидация ID артефакта (path traversal) | artifact_write, task_create_story |
| Whitelist MCP-серверов до обращения к транспорту | mcp_call |
| Логирование аргументов с маскировкой секретов (`llm.RedactSecrets`): ядро логирует каждый шаг; `tools.WithLogging(tool, logger)` — обёртка для прямых вызовов | все инструменты |

## Потокобезопасность

- Инструменты stateless (конфигурируются только конструкторами);
- `CompletionState` защищён мутексом;
- `shell_exec` читает stdout/stderr конкурентно с `sync.WaitGroup` — проверка:
  `go test -race ./internal/app/agent/tools/...`.

## Тесты

```
TestShellExec_Success / _Timeout / _CommandNotFound / _OutputTruncation / _CommandWhitelist
TestGitCommit_Success / _EmptyMessage / _Errors
TestGitStatus_Tool / TestGitDiff_Tool / TestGitLog_Tool
TestArtifactWrite_Tool / _PathTraversal / _UnknownType
TestArtifactRead_Tool / TestArtifactList_Tool
TestTaskTree_Tool / TestTaskCreateStory_Tool / TestTaskSync_Tool
TestMcpCall_Success / _ServerNotAllowed / _ServerUnavailable
TestContextGet_Stage / _Story
TestAttemptCompletion_ReturnsResult / _ReservedName
TestThink_Tool
TestSchemaFromStruct / TestToolConversion_ToOpenAIFormat
TestWithLogging / TestRedactedArgsJSON
```

```bash
go test ./internal/app/agent/tools/... -race
```
