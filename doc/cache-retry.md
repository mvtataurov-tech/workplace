# Кэш ответов и retry LLM (дни 20–21)

Код: `internal/infrastructure/llm` (`cache.go`, `retry.go`, `client.go`, `logger.go`, `projectconfig.go`, `project.go`), синхронизация с артефактами — `internal/app/cache_sync.go`.

## Кэш

```go
cache := llm.NewCache(".workplace/cache/llm")
client := llm.NewLLMClient(config, cache)
response, err := client.Chat(ctx, messages, opts) // из кэша, если запрос уже был
```

- Ключ: SHA-256 от сообщений, модели, системного промпта, температуры и `max_tokens`. Запись: `{hash}.json` (`prompt`, `response`, `timestamp`, `tokens_used`).
- TTL по умолчанию 24 часа. Для тестов часы подменяются (`SetClock`), поэтому проверка «через 25 часов» выполняется мгновенно.
- Инвалидация по артефактам: `ArtifactCacheSync.Sync()` сравнивает отпечаток артефактов каждого этапа с запомненным в `deps.json`. Изменился этап — удаляются записи с тегом этого этапа и всех следующих. Запрос помечается тегом через `ChatOptions.CacheTags`. Первое наблюдение этапа ничего не удаляет.
- Ограничение размера: при превышении `max_size` удаляются самые старые записи (по времени изменения файла).
- В кэш не попадают ошибки и ответы с `finish_reason=length`. `ChatOptions.NoCache` пропускает чтение (так работает `/retry`).
- Статистика (`stats.json`): попадания, промахи, hit ratio, сэкономленные токены. Если сервер не вернул `usage`, токены оцениваются как число рун / 3.

Команды: `/cache-stats`, `/clear-cache` (TUI и веб-чат); HTTP: `GET /api/cache/stats`, `POST /api/cache/clear`.

## Retry

| Ситуация | Поведение |
|---|---|
| таймаут, сеть, 5xx | повтор через 1s, 2s, 4s, 8s (не больше `max_delay`), всего `max_attempts` попыток |
| 429 | ждём `Retry-After` (до 2 минут), сообщение «Превышен лимит, ждем X секунд»; `insufficient_quota` не повторяется |
| 400, контекст слишком велик | история обрезается (системное и последнее сообщения остаются), «Контекст обрезан до X токенов»; до 3 обрезок, попытка не расходуется |
| 400, 401, 403 | без повторов |
| попытки исчерпаны или `model_not_found` | переход на `fallback_model`, если задана |

Стриминг повторяется только до получения первого фрагмента: уже показанный ответ заново не запрашивается. Ожидание прерывается отменой контекста.

Все события пишутся в `.workplace/logs/llm.log`:

```
2026-12-17T12:00:00+03:00 [WARN] retry op=chat model=gpt-4 attempt=1/3 delay=1s err="..."
```

## Конфигурация

См. `configs/config.example.yaml` (секции `cache:` и `llm:`). Приоритет модели: `WORKPLACE_LLM_MODEL` > YAML > JSON-файл. Для JSON-конфига доступны `fallbackModel` и `retry` (`maxAttempts`, `initialDelay`, `maxDelay`).
