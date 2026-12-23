# Аудит производительности workplace

Дата: июнь 2025 · Ветка: `perf/observability-and-optimizations`

## 1. Найденные узкие места

| # | Область | Проблема | Влияние |
|---|---------|----------|---------|
| 1 | Наблюдаемость | Нет метрик и pprof — производительность не измерялась | Слепая зона: регрессии замечались только «на глаз» |
| 2 | Storage `ListByStage` | Каждый вызов открывал и читал голову каждого `.md`; результат индексации не сохранялся между вызовами | O(N) open+read на каждую перерисовку TUI |
| 3 | Storage `UpdateStatus` | Только по одному артефакту; batch-сценарии (массовое утверждение) — N проходов | Линейный рост при пакетных операциях |
| 4 | Git PR-sync | `SyncStatuses`: N процессов `gh pr view` (лимит конкурентности 8); нет кэша состояний; синхронизация блокировала вызывающий поток | 50 веток ≈ 10–15 с на проход |
| 5 | LLM-клиент | `http.DefaultTransport`: `MaxIdleConnsPerHost = 2` — при chat+stream+моделях соединения пересоздавались (TCP+TLS handshake на запрос) | +50–150 мс на каждый «холодный» запрос |
| 6 | LLM-клиент | Список моделей запрашивался у API без кэша | Лишний HTTP-запрос при каждом открытии селектора |
| 7 | Токенизация | Эвристика «1 руна ≈ 1 токен» в fallback-пути (tiktoken уже подключён, ROAD-07) | Завышение оценки ×3–4 для английского — агрессивная обрезка контекста |

## 2. Что сделано

### 2.1 Профилирование и метрики

- **`internal/pkg/metrics`** — реестр метрик в text format Prometheus без внешних зависимостей:
  гистограммы (`workplace_op_duration_seconds{op=…}`), счётчики ошибок
  (`workplace_errors_total{op,kind}`), гейджи и динамические коллекторы.
- **`internal/observability`** — debug-сервер: `/debug/pprof/*` (net/http/pprof)
  и `/metrics`. Включение: `-debug-addr host:port` или `WORKPLACE_DEBUG_ADDR`.
- Точки инструментирования:
  - storage: `save`, `load`, `list_by_stage`, `update_statuses`, `tasks.*`;
  - git: каждая команда (`git.<подкоманда>`), `pr_view`, `pr_list`, `pr_create`;
  - llm: `chat`, `stream`, `chat_tools`, `list_models` + классификация ошибок
    (timeout/network/api/canceled/other);
  - кэш LLM: hits/misses/hit ratio/entries/size — коллектор в `/metrics`;
  - `workplace_task_sync_inflight` — активные синхронизации статусов.

### 2.2 Хранилище

- **`ArtifactIndex`** — in-memory индекс этапа/статуса артефактов с проверкой
  свежести по `(mtime, size)`. Повторный `ListByStage` отсеивает чужие этапы
  **без единого чтения файла**; изменившийся файл автоматически перестраивается.
- **`FileStore.UpdateStatuses(map[id]status)`** — batch-обновление за один проход,
  детерминированный порядок, ошибки объединяются (`errors.Join`).
  Необязательный интерфейс `BatchStatusUpdater` (type assertion — старые моки не ломаются).
- Метрики всех операций хранилища.

### 2.3 Git и синхронизация PR

- **`GitManager.PullRequestStates(branches)`** — один `gh pr list --state all
  --json headRefName,state` на все ветки вместо N×`gh pr view`.
  `TaskService.SyncStatuses` использует его через optional-интерфейс
  `batchPRStater`; при ошибке batch-запроса — откат на конкурентный поштучный путь.
- **TTL-кэш состояний PR (30 с)** в `GitManager`, инвалидация при `CreatePullRequest`.
- **`TaskService.SyncStatusesAsync()`** — фоновая синхронизация для TUI:
  возвращает канал результата, UI не блокируется; гейдж in-flight.

### 2.4 LLM-клиент

- **`DefaultTransport()`** — пул соединений: `MaxIdleConns=100`,
  `MaxIdleConnsPerHost=32`, `IdleConnTimeout=90s` (вместо дефолтных 2 на хост).
- **`ListModels` с TTL-кэшем 5 минут** (`internal/pkg/ttlcache`).
- Метрики длительностей и классов ошибок каждого запроса.

### 2.5 Бенчмарки (`make bench`)

| Бенчмарк | Путь | Критерий |
|----------|------|----------|
| `BenchmarkListByStage` (1000 артефактов) | индекс + голова файла | vs `…Naive` (полный parse всех файлов) и `…ColdIndex` |
| `BenchmarkUpdateStatuses_Batch` vs `_Loop` | batch за один проход | — |
| `BenchmarkContextBuilder_50/100Artifacts` | сборка промпта | < 1 с для 50 артефактов |
| `BenchmarkContextBuilder_Tiktoken` | цена точного BPE-подсчёта | — |
| `BenchmarkTaskSync_50_PerBranch/_Batch` | 50 веток: N вызовов vs 1 | log: число внешних вызовов gh |
| `BenchmarkLLMStream` | 200 SSE-чанков через httptest | байт/с контента |

## 3. Как пользоваться

```bash
# Метрики + профили в рантайме:
go run ./cmd/workplace -debug-addr 127.0.0.1:6060
# или WORKPLACE_DEBUG_ADDR=127.0.0.1:6060 go run ./cmd/workplace-web

curl -s localhost:6060/metrics | grep workplace_op_duration_seconds_count

# CPU-профиль 30 секунд:
go tool pprof -http=:8081 'http://localhost:6060/debug/pprof/profile?seconds=30'

# Утечки памяти (сравнение двух heap-дампов в pprof-web):
curl -s 'localhost:6060/debug/pprof/heap' > heap1.out   # ...нагрузка... 
curl -s 'localhost:6060/debug/pprof/heap' > heap2.out
```

Grafana: scrape `workplace:<addr>/metrics`; ключевые панели — p95 по `op`,
`rate(workplace_errors_total[5m])` по `kind`, `workplace_llm_cache_hit_ratio`.

## 4. Критерии успеха и как их проверять

| Критерий | Проверка |
|----------|----------|
| Дерево задач < 500 мс (100 задач) | `make bench-app`; p95 `tasks.list_*` в метриках |
| Контекст < 1 с (50 артефактов) | `BenchmarkContextBuilder_50Artifacts` |
| Память < 200 МБ (1000 артефактов) | heap-профиль после `ListByStage` на 1000 файлов |
| Покрытие бенчмарками критических путей | `make bench` |
| Нет утечек памяти | два heap-дампа с интервалом, diff в pprof |

## 5. Дальнейшие шаги (backlog)

1. **SQLite для метаданных** — если индекс на 10k+ артефактов упрётся в память;
   Markdown остаётся источником содержимого.
2. **Гейдж активных сессий** (`workplace_sessions_active`) — точка подключения:
   `app.SessionManager` (создание/удаление сессии) и UI-модель.
3. **Виртуализация списков в web-UI** — рендер только видимых строк дерева задач
   (кандидат: `internal/web` + фронтенд).
4. **Debounce навигации TUI** — объединение частых перерисовок списка задач.
5. **Batch-стриминг нескольких историй** — если API сервера поддержит
   несколько независимых генераций в одном запросе (пока не стандартизировано).
6. **Grafana-дашборд** — JSON-проvisioning поверх `/metrics`.
