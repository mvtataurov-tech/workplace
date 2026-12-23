# UI-интеграция AI-агента (AGENT-UI)

Интеграция агента (`internal/app/agent`) с пользовательскими интерфейсами:
**TUI** (Bubble Tea) и **веб** (REST + SSE). Агент запускается командой чата,
стримит мысли и вызовы инструментов в реальном времени, запрашивает
подтверждение рискованных операций и сохраняет историю сессий.

```
┌─────────────── TUI ───────────────┐   ┌──────────────── Web ────────────────┐
│ «agent <задача>» в чате           │   │ POST /api/agent/run                 │
│        ↓                          │   │        ↓                            │
│ AgentRunner (горутина + pump)     │   │ AgentService (горутина + события)   │
│        ↓ tea.Msg                  │   │        ↓ SSE                        │
│ AgentPanel + модалка Approve      │   │ GET  /api/agent/session/{id}/stream │
└───────────────────────────────────┘   └──────────────────────────────────────┘
                     ↘                       ↙
            .workplace/agent-sessions/{id}.json (история)
```

---

## 1. TUI-интеграция (AGENT-UI-01)

### Команды чата

| Команда | Действие |
|---|---|
| `agent <задача>` / `/agent <задача>` | запустить агента с задачей |
| `agent` | подсказка использования |
| `agent history` / `agent история` | последние 10 сессий |
| `agent resume <id>` / `agent продолжить <id>` | повторный запуск задачи сохранённой сессии |

Парсинг — `internal/ui/agent_commands.go` (`parseAgentCommand`), разбирается
в `App.Update` на Enter рядом с командами «утверждаю», «build», «ci».

### Архитектура

- **`internal/ui/agent_runner.go`** — `AgentRunner.Start(task)` создаёт
  `agent.Agent` (deps: LLM, реестр инструментов, UsageGuard, WorkDir) и
  запускает `Run` в горутине. Колбэки агента (`OnThought`, `OnStepStart`,
  `OnObservation`) мостятся в сообщения bubbletea через pump-канал
  (паттерн `BuildModel`). `ApprovalCallback` пушит `agentApprovalMsg` и
  блокируется до решения пользователя, таймаута (5 минут, из `Approver`)
  или отмены контекста.
- **`internal/ui/agent_panel.go`** — `AgentPanel`: состояние и отрисовка
  (AGENT-UI-02), модальное окно `RenderAgentApproval`.
- **`internal/ui/agent_app.go`** — обработка команд и сообщений в `App`
  (`runAgentCommand`, `startAgent`, `cancelAgent`, `respondAgentApproval`,
  `onAgentFinished`).

### Сообщения bubbletea

| Сообщение | Источник | Отображение |
|---|---|---|
| `agentThoughtMsg` | `OnThought` | 💭 мысль, **серая** |
| `agentToolCallMsg` | `OnStepStart` | 🔧 инструмент + аргументы + риск, **синяя** |
| `agentToolResultMsg` | `OnObservation` | ← результат (или ошибка), **белая/красная** |
| `agentApprovalMsg` | `ApprovalCallback` | ⏸ модалка подтверждения, **жёлтая** |
| `agentProgressMsg | раннер (UsageGuard) | «Итерация 5/20 · Токены: 12345/100000» |
| `agentDoneMsg` | завершение Run | итог + звуковой сигнал (BEL) |

### Подтверждение операций

Риск инструмента классифицируется ядром (`ClassifyOperation`). Если риск выше
`security.auto_approve_risk` (по умолчанию `moderate`), `Approver` блокирующе
вызывает callback:

- **TUI**: модальное окно поверх интерфейса — инструмент, аргументы, риск,
  причина, затронутые файлы. Клавиши: **Enter / y** — Approve,
  **Esc / n** — Reject. Таймаут — 5 минут (`DefaultApprovalTimeout`).
- Отклонение превращается в негативный observation: агент продолжает цикл
  и выбирает другой способ.

### Отмена и статус-бар

- **Ctrl+C** во время работы агента отменяет контекст (`AgentRun.Cancel`);
  повторный сценарий — выход из приложения как прежде.
- Статус-бар: `[Агент работает] Итерация 5/20 | Токены: 12345`.
- После завершения панель закрывается клавишей **c** (как у BuildPanel).

---

## 2. Веб-API (AGENT-UI-03)

Сервис `internal/web/agent_service.go`, обработчики —
`internal/web/agent_handlers.go`. Маршруты регистрируются, если в
`web.Options` задан `Agent *AgentService`.

| Метод и путь | Тело / ответ |
|---|---|
| `POST /api/agent/run` | req `{"task": "…", "config?": {…}}` → `{"session_id": "…"}` |
| `GET /api/agent/session/{id}` | `{status, iteration, tokens_used, approval?, result?, events[], …}` |
| `POST /api/agent/session/{id}/cancel` | отмена выполнения (409 — не выполняется) |
| `POST /api/agent/session/{id}/approve` | req `{"approved": bool}` (409 — подтверждение не ожидается) |
| `GET /api/agent/sessions` | список сессий (в памяти + из хранилища), новые сверху |

Снапшот сессии содержит поле `approval` (ожидающее подтверждение:
`request_id`, `tool`, `risk`, `reason`) — фронтенд использует его для
восстановления модалки после перезагрузки.

---

## 3. Веб-стриминг SSE (AGENT-UI-04)

`GET /api/agent/session/{id}/stream` — при подключении клиент получает
**реплей буфера событий** (до 1000), затем live-события; keepalive-пинги
каждые `agent.ui.web.stream_keepalive` (по умолчанию 30s).

| Событие | data |
|---|---|
| `thought` | `{"iteration": 5, "content": "Думаю, как лучше…"}` |
| `tool_call` | `{"name": "file_write", "args": {…}, "risk": "moderate"}` |
| `tool_result` | `{"name": …, "output": "…", "is_error": false, "duration_ms": 123}` |
| `approval_required` | `{"request_id": "…", "tool": "…", "args": {…}, "risk": "high", "reason": "…"}` |
| `progress` | `{"iteration": …, "tokens_used": …, "max_tokens": …, "max_iterations": …}` |
| `completed` | `{"summary": "…", "files_changed": […], "tokens_used": 12345, "iterations": …}` |
| `error` | `{"message": "…", "code": "agent_error"}` |
| `cancelled` | `{}` |

---

## 4. Фронтенд (AGENT-UI-05)

`internal/web/static/agent.js` — vanilla-JS компоненты (в проекте нет React,
сборки нет): `AgentChat`, `AgentControls`, `AgentProgress`, `AgentHistory`,
`AgentApproval`, `AgentToolOutput`, плюс `connectStream(sessionId, handlers)`
и `AgentUI.mount({chatEl, controlsEl, progressEl, historyEl, taskInput})`.

Подключение в `index.html`: `<script src="/agent.js"></script>` (CSP уже
разрешает `'self'`). Браузерные уведомления — Notification API при
`completed`/`error`/`cancelled`.

---

## 5. Сессии и история (AGENT-UI-06)

Каждая сессия сохраняется в `.workplace/agent-sessions/{id}.json`:

```json
{
  "id": "32-hex-символа",
  "task": "…",
  "started_at": "…",
  "completed_at": "…",
  "status": "running|completed|cancelled|failed",
  "iterations": 15,
  "tokens_used": 45678,
  "messages": [ … ],
  "result": {"final_answer": "…", "files_changed": […], "duration_ms": 61000}
}
```

Хранилище — `internal/app/agent/sessions.go` (`SessionStore`: Save/Get/List,
валидация ID от path traversal). TUI: «agent history» / «agent resume <id>»;
веб: `GET /api/agent/sessions`.

---

## 6. Уведомления (AGENT-UI-07)

- **TUI**: звуковой сигнал терминала (BEL) при завершении + сообщение
  в статус-баре (`✓ агент завершён`).
- **Веб**: браузерное уведомление (Notification API).
- **Webhook** (опционально): `internal/app/agent/notify.go` — POST JSON
  `{"event": "agent_session_finished", "session": {…}}` на
  `agent.ui.notifications.webhook_url` (шлюзы Slack/Telegram).

---

## 7. Конфигурация

Секция `agent.ui` в `.workplace/config.yaml`:

```yaml
agent:
  ui:
    tui:
      show_thoughts: true        # стримить мысли агента в панель
      show_tool_calls: true      # показывать вызовы инструментов
      sound_notification: true   # BEL при завершении
    web:
      cors_origins: ["http://localhost:3000"]
      stream_keepalive: 30s      # период SSE-пингов
    notifications:
      enabled: true
      webhook_url: ""            # опционально: Slack/Telegram-шлюз
```

Загрузка — `agent.LoadAgentUIConfig` (значения по умолчанию применяются,
отсутствие файла не ошибка).

---

## 8. Тесты (AGENT-UI-08)

| Тест | Покрывает |
|---|---|
| `TestAgentCommand_Parse` | парсинг «agent <задача>», history, resume |
| `TestAgentPanel_Update` / `_HiddenThoughts` / `_LimitLines` | стриминг мыслей, цвета, лимит строк |
| `TestAgentPanel_ViewStates`, `TestRenderAgentApproval` | отрисовка и модалка |
| `TestAgentRunner_Approve` / `_Reject` / `_Cancel` | подтверждение (TUI), отмена |
| `TestAgentAPI_Run` / `_Stream` / `_Cancel` / `_Approve` / `_SessionNotFound` | REST + SSE (httptest) |
| `TestAgentSessions_SaveAndLoad` (+ List/InvalidIDs) | хранилище сессий |
| `TestNotifier_*`, `TestLoadAgentUIConfig*` | webhook и конфиг |

Запуск: `go test ./internal/ui/... ./internal/web/... ./internal/app/agent/...`

---

## 9. Подключение в cmd (пример)

```go
svc := web.NewAgentService(llmClient, toolRegistry, agentCfg)
svc.SetWorkDir(".")
svc.SetStore(agent.NewSessionStore("."))
if uicfg.Notifications.Enabled && uicfg.Notifications.WebhookURL != "" {
    svc.SetNotifier(agent.NewNotifier(uicfg.Notifications.WebhookURL))
}

srv, err := web.New(web.Options{
    // … остальные опции …
    Agent: svc,
})
```
