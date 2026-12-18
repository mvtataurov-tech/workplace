# MCP Gateway: Jira и Confluence

Адаптер, совместимый с концепциями MCP: ресурсы (чтение) и инструменты (действия) над REST API Jira и Confluence. Полный протокол MCP (stdio, SSE) не реализуется; интерфейсы позволяют позже подключить настоящие MCP-серверы без изменений вызывающего кода.

## Структура

| Файл | Назначение |
|------|------------|
| `internal/domain/mcp.go` | `ExternalTask`, `ExternalDocument`, `ExternalRef`, ключи метаданных `external_id`, `external_url`, `external_system` |
| `internal/infrastructure/mcp/provider.go` | `ResourceProvider`, `ToolProvider`, `MCPClient`, ошибки `ErrUnauthorized`, `ErrNotFound`, `ErrUnsupported`, `APIError` |
| `.../client.go` | HTTP/JSON-клиент: Basic и Bearer, таймаут на попытку, повторы (сетевые ошибки, 429, 5xx; `Retry-After`) с параметрами `llm.RetryConfig` |
| `.../config.go` | секция `mcp` в `.workplace/config.yaml`, токен из переменной окружения (`token_env`), `${VAR}` в `url` и `username` |
| `.../jira.go` | создание задач (ADF), перевод статуса через Transition API, чтение и поиск задач |
| `.../confluence.go`, `htmlmd.go` | чтение и поиск страниц, конвертация формата хранения Confluence в Markdown |
| `.../registry.go` | реестр клиентов, `FetchExternal` по ссылке артефакта |
| `internal/app/context_external.go` | подмешивание внешнего содержимого в `ContextBuilder` |
| `internal/app/external_export.go` | `StoryExporter`: создание историй в Jira при утверждении этапа Stories |

Пример настроек — `configs/config.example.yaml` (секция `mcp`). Зависимости в `go.mod` не добавлялись: HTML конвертируется собственным небольшим конвертером, повторы используют `llm.RetryConfig`.

## Внешнее содержимое в контексте

У артефакта в front-matter задаётся `external_id` (страница Confluence или ключ Jira) и/или `external_url`. `BuildForStage` и `BuildForStory` запрашивают актуальный текст (таймаут 3 с, запросы параллельны) и подставляют его вместо локального тела:

```text
### Формат приветствия

[Внешний источник: Confluence] Актуальные требования:
# Требования

Система **должна** поддерживать «вход».
- по email
```

Недоступность системы (ошибка, таймаут, пустой ответ) не прерывает сборку: используется локальная копия, предупреждение доступно через `ExternalWarnings()` и необязательный логгер `SetExternalLogger`. Подключение: `builder.SetExternal(registry, 0)` или `codeGenerator.SetExternal(registry, 0)`.

## Экспорт историй в Jira

При включённой Jira приложение при запуске регистрирует `StoryExporter` как обработчик утверждения (`StageManager.SetApprovalHook`). При утверждении этапа Stories для историй без `external_id` создаются задачи; ключ (`WP-42`), ссылка и `external_system: jira` записываются в метаданные и попадают в тот же коммит `Approve stories`. Повторное утверждение дубликатов не создаёт. Сбой Jira не блокирует утверждение: первая ошибка прекращает экспорт и передаётся в журнал.

Ограничения: обработчик вызывается синхронно под блокировкой Stage Manager (предел 20 с на весь экспорт); обратная синхронизация статусов в Jira (`UpdateTaskStatus`) реализована в клиенте, но к смене статуса историй в таск-трекере не подключена; Notion не реализован.
