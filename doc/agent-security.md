# Безопасность AI-агента (AGENT-SEC-01…08)

Система безопасности агента (`internal/app/agent`) не позволяет выполнять
опасные операции без подтверждения пользователя: классифицирует риск каждого
вызова инструмента, проверяет shell-команды по whitelist/blacklist, защищает
файловую систему от path traversal и symlink escape, логирует все операции
с маскировкой секретов и ограничивает расход токенов/стоимости сессии.

```
┌─────────────┐   tool_call    ┌──────────────────────────────────────────┐
│    LLM      │ ─────────────► │ executeTool                              │
└─────────────┘                │  1. ClassifyOperation → OperationRisk    │
                               │  2. Approver.Request (auto/user, 5 мин)  │
                               │  3. Tool.Execute (+ Sandbox для путей)   │
                               │  4. AuditLogger.Log (JSON, маскировка)   │
                               └──────────────────────────────────────────┘
```

## AGENT-SEC-01: классификация операций

```go
type OperationRisk int
const (
    RiskSafe       OperationRisk = iota // чтение файлов, git status/log/diff, think
    RiskModerate                        // запись файлов, git commit
    RiskHigh                            // shell_exec, git push, удаление файлов
    RiskCritical                        // rm -rf /, git push --force, mcp_call
)
```

- `DefaultToolRisk(name)` — базовый риск инструмента; неизвестный инструмент
  считается **RiskHigh** (консервативно: спросить пользователя).
- `ClassifyOperation(name, args)` — учитывает аргументы: для `shell_exec`
  опасные паттерны (`rm -rf /`, `git push --force`, `curl … | sh`,
  `dd of=/dev/*`, `mkfs /dev/*`) повышают риск до **RiskCritical**.
- Каждый `ToolResult` несёт поле `Risk` — UI показывает бейдж риска,
  аудит-лог пишет строкой (`"risk": "high"`).

## AGENT-SEC-02: политика безопасности

```go
type SecurityPolicy struct {
    AutoApproveRisk   OperationRisk // до этого риска — автоподтверждение
    AllowedCommands   []string      // whitelist regex для shell_exec
    BlockedCommands   []string      // blacklist (приоритет выше whitelist)
    BlockedPaths      []string      // пути, которые нельзя читать/писать
    MaxFileSize       int64         // лимит записываемого файла (1 МБ)
    MaxShellOutput    int           // лимит вывода shell (100 КБ)
    MaxIterations     int           // лимит итераций агента (20)
    RequireCompletion bool          // обязателен attempt_completion
    MaxTokensPerSession int         // лимит токенов сессии (100k)
    MaxCostUSD        float64       // лимит стоимости сессии (0 — без лимита)
    AuditLog          string        // путь аудит-лога
}
```

### Пример `.workplace/config.yaml`

```yaml
agent:
  model: gpt-4o-mini
  max_iterations: 20
  security:
    auto_approve_risk: moderate      # safe|moderate — авто; high|critical — спросить
    allowed_commands:
      - "^go (build|test|vet|fmt)"
      - "^npm (test|run (build|lint))"
      - "^make (test|build)"
    blocked_commands:
      - "rm -rf /"
      - "git push --force"
      - "curl.*\\|.*sh"
    blocked_paths:
      - "/etc"                       # абсолютный путь
      - ".workplace/secrets"         # от корня проекта
    max_file_size: 1048576           # 1 МБ
    max_shell_output: 102400         # 100 КБ
    max_tokens_per_session: 100000
    audit_log: .workplace/logs/agent-audit.log
```

Загрузка:

```go
cfg, err := agent.LoadAgentConfig(".workplace/config.yaml") // cfg.Security
pol, err := agent.LoadSecurityPolicy(".workplace/config.yaml") // только политика
```

### Примеры политик

| Сценарий | auto_approve_risk | allowed_commands |
|---|---|---|
| Разработчик за рулём (дефолт) | `moderate` | пусто (кроме blacklist всё можно) |
| CI-агент: только сборка/тесты | `safe` | `^go (build\|test)`, `^make test` |
| Автономная работа ночью | `high` + blacklist | `^(go\|npm\|make) `, блокировка force-push |

## AGENT-SEC-03: подтверждение операций

```go
type ApprovalRequest struct {
    ToolName      string
    Args          map[string]any
    Risk          OperationRisk
    Reason        string   // объяснение агента (аргумент «reason»)
    FilesAffected []string // path/file/paths из аргументов
}

type ApprovalCallback func(ctx context.Context, req ApprovalRequest) (bool, error)
```

Логика `Approver.Request`:

1. `Risk <= AutoApproveRisk` → автоподтверждение (`approved_by: "auto"`),
   callback не вызывается.
2. Иначе — блокирующий вызов `ApprovalCallback` с таймаутом **5 минут**
   (`DefaultApprovalTimeout`, настраивается через `SetTimeout`).
3. Пользователь отклонил → `(false, "user", nil)`; агент превращает это в
   негативный observation («операция не подтверждена — выбери другой способ»).
4. Таймаут → `ErrApprovalTimeout`; сбой UI → ошибка callback.
5. **Fail-closed**: риск высокий, а callback не задан (нет UI) → операция
   отклоняется (`ErrApprovalRejected`).

Интеграция с UI:

- **TUI** — модальное окно с деталями операции (инструмент, риск, аргументы,
  файлы), кнопки Approve/Reject.
- **Web** — SSE-событие `approval_required` с JSON `ApprovalRequest`,
  ответ пользователя через REST API разблокирует callback.

## AGENT-SEC-04: песочница shell_exec

- Таймаут процесса — через `context.WithTimeout` (в `ShellExecTool`, по умолчанию 60 c).
- Лимит вывода — `Sandbox.TruncateOutput` / `collectStream`: усечение с пометкой
  `[output truncated]` при превышении `max_shell_output`.
- `SecurityPolicy.CheckCommand`:
  - **blacklist** (`blocked_commands`) проверяется первым, приоритет выше whitelist;
  - **whitelist** (`allowed_commands`): команда разбивается на сегменты по
    разделителям shell (`|`, `&`, `;`, подстановки `` `$()<> ``) — **каждый**
    сегмент обязан совпасть с паттерном, иначе инъекция «`ls; rm -rf /`»
    обходила бы проверку;
  - невалидный regex → ошибка при `Compile()`/загрузке.
- Интерактивные команды: stdin процесса не подключается (стриминг только
  stdout/stderr).
- Все выполненные команды логируются в аудит (`tool_name=shell_exec`, аргументы
  с маскировкой секретов).

## AGENT-SEC-05: защита файловой системы

`Sandbox` (конструктор `NewSandbox(root, policy)`):

| Проверка | Метод | Ошибка |
|---|---|---|
| Path traversal (`../../etc/passwd`) | `ResolvePath` → safeJoin | `ErrBlockedPath` |
| Symlink escape (`link → /outside`) | `resolveSymlinks` (EvalSymlinks ближайшего предка) | `ErrSymlinkEscape` |
| Blocked paths | `BlockedPathMatch` (через `filepath.Rel`, а не HasPrefix — `/etc` ≠ `/etc-backup`) | `ErrBlockedPath` |
| Размер файла (`max_file_size`) | `CheckFileSize` / `WriteFile` | `ErrFileTooLarge` |

Атомарная запись: `Sandbox.WriteFile` пишет во временный файл того же каталога
(`.<имя>.tmp-*`) и делает `rename` — при сбое целевой файл остаётся прежним,
временный удаляется.

## AGENT-SEC-06: аудит и логирование

```go
type AuditEntry struct {
    Timestamp  time.Time
    SessionID  string
    Iteration  int
    ToolName   string
    Args       map[string]any // с маскировкой секретов
    Risk       OperationRisk
    Approved   bool
    ApprovedBy string         // "auto" или "user"
    Duration   time.Duration  // в JSON — duration_ms
    Result     string         // успех/ошибка (маскируется)
}
```

- Файл: `.workplace/logs/agent-audit.log`, по одной JSON-строке на вызов,
  append-only, права **0600**.
- Маскировка: аргументы сериализуются → `llm.RedactSecrets` (Bearer-токены,
  sk-ключи, URL-креды, catch-all ghp_/AKIA/api_key=…) → обратный разбор;
  поле `Result` маскируется напрямую.
- Ротация: при превышении **100 МБ** (`DefaultAuditMaxSize`) активный файл
  переименовывается в `agent-audit.log.<timestamp>` и открывается новый.
  Лимит настраивается через `NewAuditLoggerWithLimit` (используется в тестах).

Пример записи:

```json
{"timestamp":"2025-01-30T10:15:00Z","session_id":"sess-42","iteration":3,"tool_name":"shell_exec","args":{"command":"go test ./..."},"risk":"high","approved":true,"approved_by":"user","duration_ms":842,"result":"ok"}
```

## AGENT-SEC-07: защита от злоупотреблений

`UsageGuard` накапливает токены и стоимость по ответам LLM:

```go
guard := agent.NewUsageGuard(cfg.Security.MaxTokensPerSession, cfg.Security.MaxCostUSD)
a := agent.NewAgent(cfg, agent.AgentDeps{..., Usage: guard})
```

- После каждого ответа `Run` проверяет `Exceeded()`; при превышении:
  счётчики попадают в `AgentResult` (`TotalTokens`, `CostUSD`,
  `UsageLimited=true`), вызывается callback `OnUsageLimit(snap)`, цикл
  останавливается с `ErrUsageLimitReached`.
- Лимит 0 означает «без ограничения» по соответствующему измерению.

## AGENT-SEC-08: тестирование

| Тест | Что проверяет |
|---|---|
| `TestSecurityPolicy_BlockedCommand` | blacklist возвращает `ErrBlockedCommand`, приоритет над whitelist |
| `TestSecurityPolicy_AllowedCommand` | whitelist пропускает разрешённые, блокирует инъекции по сегментам |
| `TestClassifyOperation` / `TestParseOperationRisk` | уровни риска и критические shell-паттерны |
| `TestSecurityPolicy_LoadFromYAML` | загрузка секции agent.security из config.yaml |
| `TestApprovalCallback_AutoApprove` | RiskSafe/Moderate — автоподтверждение без callback |
| `TestApprovalCallback_UserApprove` / `_UserReject` | решение пользователя для RiskHigh |
| `TestApprovalCallback_Timeout` | 5-минутный таймаут → `ErrApprovalTimeout` |
| `TestApprovalCallback_FailClosedWithoutUI` | нет callback при высоком риске → отклонение |
| `TestSandbox_PathTraversal` | `../../etc/passwd` и аналоги блокируются |
| `TestSandbox_BlockedPath` | blocked_paths (относительные и абсолютные), WriteFile тоже |
| `TestSandbox_MaxFileSize` | лимит размера + атомарная запись без временных файлов |
| `TestSandbox_SymlinkEscape` | симлинк вне песочницы → `ErrSymlinkEscape` |
| `TestAuditLog_SecretsMasked` | Bearer/sk-токены не попадают в лог, права 0600 |
| `TestAuditLog_Rotation` | архивация при превышении лимита, валидность JSON |
| `TestUsageGuard_*` | лимиты токенов и стоимости |
| `TestAgentSecurity_ApprovalAndAudit` / `_UserRejectsOperation` | сквозная интеграция с ReAct-циклом |

## Подключение (сборка агента)

```go
cfg, _ := agent.LoadAgentConfig(filepath.Join(workDir, ".workplace", "config.yaml"))
pol := cfg.SecurityPolicyWithDefaults()

auditPath := filepath.Join(workDir, pol.AuditLog)
al, err := agent.NewAuditLogger(auditPath)
if err != nil { return err }
defer al.Close()

guard := agent.NewUsageGuard(pol.MaxTokensPerSession, pol.MaxCostUSD)

a := agent.NewAgent(cfg.AgentConfig, agent.AgentDeps{
    LLM:       provider,
    Registry:  registry,
    WorkDir:   workDir,
    Security:  &pol,
    SessionID: sessionID,
    Audit:     al,
    Usage:     guard,
    Approval: func(ctx context.Context, req agent.ApprovalRequest) (bool, error) {
        // TUI: модальное окно; Web: SSE approval_required + REST-ответ.
        return ui.RequestApproval(ctx, req)
    },
})
```
