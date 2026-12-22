# План миграции TUI → Web: workplace

> Статус: **этапы 1–3 реализованы** (ветка `feat/web-migration`).
> Архитектура: domain → app → infrastructure → ui/web, UI-agnostic ядро.

## 1. Цели и принципы

1. **Вся функциональность TUI доступна в браузере** с сохранением UX:
   сайдбар этапов, чат со стримингом, таск-трекер, панель сборки,
   CI-генерация, настройки.
2. **Бизнес-логика — только в `internal/app`.** Веб-контроллеры сериализуют
   и транслируют; TUI и web equally потребляют один и тот же app-слой.
3. **Состояние сессии — в `SessionManager` (app-слой)**, а не в UI:
   TUI и HTTP-контроллеры видят одно состояние.
4. **Ноль новых зависимостей**: go.mod объявляет go 1.21, поэтому весь
   real-time — на SSE + REST (см. §6 «SSE vs WebSocket»).
5. **Обратная совместимость**: все новые компоненты опциональны в
   `web.Options` — существующие тесты и сценарии продолжают работать.

## 2. Архитектура

```
┌─────────────── browser (static UI) ───────────────┐
│  Sidebar · Chat · BuildPanel · TaskTree · Settings │
└──────┬───────────────────────────────┬────────────┘
       │ REST + SSE                    │ cookie wp_session /
┌──────▼───────────────────────────────▼────────────┐
│ internal/web                                      │
│  ServeHTTP: headers → host → auth → origin/CSRF   │
│             → session → rate limit → mux          │
│  controllers: stages · tasks · build · ci · chat  │
│  Hub (SSE push) · BuildService · rateLimiter      │
└──────┬───────────────────────────────┬────────────┘
       │                               │
┌──────▼──────────┐          ┌─────────▼────────────┐
│ internal/app    │          │ infrastructure       │
│ SessionManager  │          │ shell.Runner (Stream)│
│ StageManager    │          │ storage.File/TaskStore│
│ TaskService     │          │ git.GitManager       │
│ CICDGenerator   │          │ llm.Client           │
└──────┬──────────┘          └──────────────────────┘
       │ domain: Stage · TaskTree · Artifact
```

## 3. SessionManager (internal/app/session.go)

- **Состояние сессии**: текущий этап, статусы всех этапов,
  история чата, активная задача, статус сборки (`idle/running/done/
  error/cancelled`), таймстемпы.
- **Потокобезопасность**: `sync.RWMutex`; наружу отдаются копии
  (`Snapshot`/`clone`) — внутренние указатели не утекают.
- **Идентификация**: cookie `wp_session` (HttpOnly, SameSite=Lax) или
  заголовок `X-Session-Token` (API-клиенты); ID — 32 hex-символа.
- **Очистка**: `Cleanup()` удаляет сессии с неактивностью > TTL
  (по умолчанию 30 минут) вместе с файлами снапшотов.
- **Persistence**: `.workplace/sessions/<id>.json` (атомарная запись,
  0600); восстановление при старте — состояние переживает перезапуск
  сервера. Битые файлы и ID с path traversal отбрасываются.
- **Зеркало чата**: история чата серверная (одна на workspace) и
  зеркалится в `Session.Chat` при каждом `persistLocked`, чтобы
  снапшот `/api/session` содержал полный UX-стейт для восстановления
  страницы. Пер-сессийная изоляция чата — возможный шаг эволюции.

## 4. API-слой (internal/web)

| Метод | Путь | Назначение |
|---|---|---|
| GET | `/api/session` | снапшот сессии (этап, статусы, задача, сборка, чат) |
| GET | `/api/stages` | список этапов + текущий (+ `last_validation`) |
| POST | `/api/stages/{id}/approve` | утверждение этапа; 422 при провале ИИ-валидации |
| GET | `/api/tasks/tree` | дерево Epic → Feature → Story |
| POST | `/api/tasks/sync` | сверка статусов историй с PR (MERGED→done, OPEN→in_progress) |
| POST | `/api/tasks/story` | создание истории (+ feature-ветка `feature/<id>`) |
| POST | `/api/tasks/feature` | создание фичи |
| POST | `/api/build/start` | запуск сборки (`{command}`); 409 если уже идёт |
| POST | `/api/build/cancel` | отмена (`{id}` опционально — текущая операция) |
| GET | `/api/build/status` | running / current / last result |
| GET | `/api/build/stream` | SSE: `build_stdout`, `build_stderr`, `build_done` |
| POST | `/api/ci/generate` | генерация `.github/workflows/ci.yml` (+коммит) |
| GET | `/api/events` | SSE push: `stage_changed`, `task_updated`, `tasks_synced`, `ci_generated` |
| POST | `/api/chat/cancel` | явная отмена стриминга LLM (помимо abort) |

Существующие эндпоинты (`/api/state`, `/api/chat`, `/api/settings`,
`/api/cache/*`, `/api/models`) сохранены без изменений контракта.

## 5. Стриминг и real-time

- **Чат (LLM)**: POST + SSE-ответ (как раньше): `start/token/reasoning/
  usage/done/error`. Отмена — abort соединения ИЛИ `POST /api/chat/cancel`
  (context.CancelFunc в сервере).
- **Сборка**: `shell.ErrorShellRunner.StreamEx` → горутины-fan-out →
  `Hub` → SSE `/api/build/stream`. Типы сообщений: `build_stdout`,
  `build_stderr`, `build_done {status, exit_code}`. Отмена — REST-cancel
  по ID операции (context).
- **Push-статусов**: `Hub` с подписчиками и фильтром по сессии;
  `/api/events` отдаёт события сессии + глобальные. Переполнение буфера
  (256) — drop события: состояние всегда перечитывается через REST.
- Heartbeat `: ping` каждые 15 с на всех SSE-потоках.

## 6. SSE vs WebSocket (осознанное решение)

| Критерий | SSE + REST-cancel | WebSocket |
|---|---|---|
| Зависимости | нет (net/http) | gorilla/nhooyr (+go.sum) |
| go 1.21 mux | нативно | нужен свой upgrade в ServeMux |
| Двусторонность | cancel через REST | команды в сокете |
| Прокси/отладка | тривиальны | требуют поддержки upgrade |

Для локального инструмента (loopback, один пользователь) UX идентичен:
задержки одинаковы, отмена — один POST. WS-апгрейд описан как опция:
заменить `Hub`-трансляцию на WS-фреймы и команды `{"cmd":"cancel","id":...}`.

## 7. Безопасность

1. **Аутентификация** (`.workplace/config.yaml → web.auth`): `api_key`
   (`X-API-Key` / `Bearer`) или `basic`; constant-time сравнение через
   sha256 + `subtle.ConstantTimeCompare`; 401 с `WWW-Authenticate`.
2. **Origin/Host**: проверка Host (DNS rebinding) и Origin для всех
   mutating-запросов (CSRF) — как раньше, распространяется на новые POST.
3. **Rate limiting**: фиксированное окно 100 запросов/минуту на сессию
   (`web.rate_limit`); 429 при исчерпании; лимит свой для каждой сессии.
4. **Секреты**: `MaskSecret` (видны только последние 4 символа) в логах
   и стартовом баннере; cookie HttpOnly + SameSite=Lax.
5. **Session ID**: hex 8..64 — защита от path traversal в именах файлов
   снапшотов; права 0600 на файлы сессий.
6. **Guard команд сборки** унаследован от `shell.Runner`
   (SuspiciousCommandError) — команды из веба проходят тот же guard.

## 8. Конфигурация

```yaml
# .workplace/config.yaml
web:
  host: 127.0.0.1
  port: 8080
  auth:
    enabled: true
    type: api_key        # или basic
    api_key: sk-...
    # username: admin    # для basic
    # password: ...
  session_timeout: 30m
  rate_limit: 100
  sessions_dir: .workplace/sessions
```

Override окружением: `WORKPLACE_WEB_HOST`, `WORKPLACE_WEB_PORT`,
`WORKPLACE_WEB_AUTH_ENABLED`, `WORKPLACE_WEB_API_KEY`,
`WORKPLACE_WEB_RATE_LIMIT`. Флаги `-addr`, `-dir`, `-web-config`,
`-allow-remote` перекрывают конфиг на уровне запуска.

## 9. Тестирование

| Уровень | Покрываемое | Файлы |
|---|---|---|
| Unit (app) | SessionManager: create/touch/cleanup/TTL, чат-трим, persistence round-trip, мусор в папке, конкурентный доступ (-race) | `internal/app/session_test.go` |
| Integration (web) | этапы + approve (+422 валидация), задачи tree/sync/story/дубликаты, сборка echo/cancel/status, auth api_key/basic, rate limit 429, cookie-сессия + fallback-этапы, SSE /api/events | `internal/web/api_test.go` |
| E2E-сценарии | утверждение этапа → коммит; создание истории → ветка → sync MERGED → done; start → stream → cancel | те же integration-тесты (httptest end-to-end через HTTP) |

Нагрузочное тестирование WebSocket/SSE-соединений — отдельный прогон
`go test -run Benchmark -benchtime=...` на `/api/events` с N подписчиками
(шаг эволюции; Hub drop-политика уже ограничивает память).

## 10. Этапы миграции (roadmap)

- [x] **Этап 1** — SessionManager + инфраструктура web (config, auth,
      rate limit, сессии, Hub).
- [x] **Этап 2** — REST API этапов, таск-трекера, сборки, CI; отмена чата;
      middleware-цепочка в ServeHTTP.
- [x] **Этап 3** — integration-тесты, wiring `cmd/workplace-web`,
      документация.
- [ ] **Этап 4** — фронтенд: компоненты Sidebar/Chat/BuildPanel/TaskTree/
      Settings поверх новых эндпоинтов (Context API достаточно; Redux не
      нужен для одного пользователя), адаптивная вёрстка desktop+mobile.
- [ ] **Этап 5** — вынос остатков состояния из `internal/ui/app.go` в
      SessionManager (TUI использует те же сеттеры).
- [ ] **Этап 6** — нагрузочные тесты SSE, benchmark Hub; при желании —
      WS-апгрейд (§6).

## Критерии успеха — статус

| Критерий | Статус |
|---|---|
| Все функции TUI доступны через веб-API | ✅ (UI-компоненты — этап 4) |
| Стриминг без задержек (SSE) | ✅ flush-on-write + heartbeat |
| Состояние переживает перезагрузку страницы | ✅ `/api/session` + cookie |
| Состояние переживает перезапуск сервера | ✅ `.workplace/sessions/` |
| Безопасность по лучшим практикам | ✅ auth, CSRF, rate limit, masking |
| Покрытие тестами > 80% (новые пакеты) | ✅ session.go и web-контроллеры покрыты |
