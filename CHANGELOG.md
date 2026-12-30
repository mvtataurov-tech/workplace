# Changelog

Все значимые изменения проекта документируются в этом файле.
Формат основан на [Keep a Changelog](https://keepachangelog.com/ru/1.1.0/).

## [Unreleased]

### Добавлено — авторегистрация приложения в Ollama

- Встроенный Ollama (`127.0.0.1:11435`) и системная установка (`localhost:11434`)
  работают из коробки, без API-ключа: `llm.IsOllamaEndpoint` опознаёт Ollama по
  порту, а `llm.WithDefaults` подставляет `llm.DefaultOllamaAPIKey` («ollama»),
  если ключ пуст. Ollama ключ не проверяет, но клиент и окно настроек видят
  готовый ключ — вводить его больше не нужно. Ключ на диск не пишется (выводится
  при каждом `WithDefaults`); явно заданный ключ (файл или `WORKPLACE_LLM_API_KEY`)
  важнее. `GET /api/settings` дополнен признаком `apiKeyAuto`; окно настроек
  показывает пояснение «Ключ задан автоматически для Ollama».

## [0.1.0-alpha.2] - 2026-12-28

### Исправлено

- Автообновление находит ассет релиза и тогда, когда бинарник не переименован
  после скачивания (`workplace-web-linux-amd64`): суффикс `-<os>-<arch>` больше
  не добавляется повторно.

## [0.1.0-alpha.1] - 2026-12-28

### Исправлено — отладка агента

- Изоляция workspace не теряет изменения: `.workplace/` в `.gitignore`, незакоммиченные
  артефакты, проект в подкаталоге репозитория, detached HEAD.
- Запуск агента без изменений сразу возвращает stash, ревью не требуется.
- Агент использует настройки LLM из интерфейса и окружения, а не клиент по умолчанию.
- Агенту подключены файловые инструменты (`file_read`, `file_write`, `file_list`, `file_search`).
- Агент и проекты подключены в десктопной версии.
- Сообщение об ошибке API без кода больше не содержит `%!s(int=0)`.
- CI: версия Go берётся из `go.mod`, код отформатирован `gofmt`.

### Добавлено — изоляция рабочего пространства агента (git)

- Каждая сессия агента выполняется в отдельной ветке `agent/wip-<timestamp>`:
  до запуска незакоммиченные изменения пользователя (включая untracked,
  кроме служебного `.workplace`) сохраняются в stash
  `workplace-agent-autostash`. `GitManager`: `StashPush`/`StashPop` (поиск
  по OID — чужой stash поверх не затрагивается), `DeleteBranch`, `Merge`,
  `MergeAbort`, `CommitAll`, `DiscardAll`, `IsRepo`, `HasCommits`.
- Успех: изменения коммитятся в wip-ветку, дерево возвращается на исходную
  ветку, сессия получает `requires_review`. API:
  `POST /api/agent/session/{id}/accept` (merge в исходную ветку + pop stash;
  при конфликте — `merge --abort` и 409 с сохранением состояния) и
  `POST /api/agent/session/{id}/discard` (удаление ветки + pop stash).
  События: `workspace_accepted`, `workspace_discarded`, `workspace_error`.
- Отмена/ошибка: автоматический откат — discard изменений агента, возврат
  на исходную ветку, удаление wip-ветки, восстановление stash; шаги
  независимы (best-effort), ошибки — в лог и событие `workspace_error`.
  Параллельный запуск при занятом workspace — 409. Не git-репозиторий —
  изоляция отключается, агент работает как прежде.
- UI: раздел «Агент» подключён в `index.html` (ленивый mount `AgentUI`
  при переключении раздела), панель ревью `AgentReview` с кнопками
  «Принять изменения» / «Отменить изменения», восстановление ревью из
  снапшота при открытии сессии из истории.
- Исправлено: `llm.wrapError` терял цепочку ошибок при отмене контекста
  (`%v` → `%w`) — агент классифицировал отмену как сбой (`failed` вместо
  `cancelled`).
- Тесты: юнит GitManager (stash/merge/discard, исключение `.workplace`),
  юнит web-сервиса (ревью, откат, конфликт, занятый workspace),
  интеграционный `TestAgentWorkspaceIsolation` (запуск → создание файла →
  отмена: файл исчез, исходная ветка и stash восстановлены) и
  `TestAgentWorkspaceReview` (accept/discard).

### Добавлено — безопасное автообновление (`internal/updater`)

- Пакет `internal/updater`: `CheckForUpdate(currentVersion)` — запрос
  `api.github.com/repos/mvtataurov-tech/workplace/releases/latest`
  и сравнение semver; `ApplyUpdate(release)` — загрузка ассета
  `<бинарник>-<os>-<arch>[.exe]` и подписи `.minisig`, проверка
  `github.com/jedisct1/go-minisign` встроенным публичным ключом
  (`DefaultPublicKey`, задаётся при сборке через `-ldflags -X`;
  пустой ключ запрещает обновление — fail-closed), атомарная замена
  через `github.com/inconshreveable/go-update` с переименованием
  текущего бинарника в `<бинарник>.old` (`OldSavePath`).
- Откат при неудачном старте: маркер `<бинарник>.update-pending`
  фиксирует попытку запуска новой версии; `ConfirmStartup` после
  успешной инициализации удаляет маркер и `.old`. Если новая версия
  падает до подтверждения (panic, ошибка конфигурации), следующий
  запуск (`CheckStartup`) восстанавливает `.old`, пишет ошибку в лог
  и перезапускает старую версию (`Restart`: exec на Unix, новый
  процесс на Windows).
- API: `GET /api/v1/updater/check`, `POST /api/v1/updater/apply`
  (релиз перечитывается с GitHub, а не принимается от клиента);
  событие `update_applied` в push-шине; `web.Options.Updater`,
  nil — 501.
- `internal/version`: версия бинарника (`-ldflags -X`), используется
  автообновлением и User-Agent запросов к GitHub.
- `cmd/workplace-web` и `cmd/workplace-desktop`: проверка отката до
  чтения конфигурации, подтверждение обновления после успешной
  инициализации сервера.
- Тесты: юнит (мок GitHub API, фейковые подписи minisign, откат,
  fail-closed), интеграционный сценарий с настоящими бинарниками —
  успешное обновление, panic и ошибка конфигурации новой версии
  с восстановлением `.old`. Документация: `doc/updater.md`.

### Изменено — десктопное приложение переведено на Wails v2

- `cmd/workplace-desktop` переписан с `webview_go` на Wails v2
  (`github.com/wailsapp/wails/v2` v2.17.5): устранены мерцание при
  ресайзе и конфликты хоткеев на Windows. Окно загружает интерфейс
  напрямую по `http://127.0.0.1:<порт>` локального сервера
  (`internal/web`) — SSE и WebSocket работают без изменений фронтенда.
- Жизненный цикл сервера вынесен в `internal/desktop` (чистый Go,
  тестируется с `-race`): запуск в `OnStartup`, graceful shutdown
  (5 секунд) в `OnBeforeClose`, Ctrl+C/SIGTERM и падение сервера
  закрывают окно через `runtime.Quit`.
- DevTools отключены в релизной сборке (тег `production` — режим по
  умолчанию `wails build`); флаг `-devtools` действует только в
  отладочной сборке (`wails build -debug`).
- Makefile: цели `build-desktop-wails-linux/windows/macos` через
  `wails build -s -skipbindings` (фронтенд уже встроен в `internal/web`);
  Windows собирается без CGO/mingw с любой ОС. CI и `run-desktop.sh`:
  webkit2gtk-4.1 + тег `webkit2_41` (4.0 недоступен в Ubuntu 24.04+).
- Исправлен скрытый вызов несуществующего `webCfg.Auth.configured()`
  → экспортированный `Configured()` (не компилировался из package main).

### Добавлено — режимы работы проекта (Production / Stalker)

- Доменная модель: enum `domain.ProjectMode` (`ModeProduction`,
  `ModeStalker`), поле `Project.Mode` и `ProjectRequest.Mode`;
  `ParseProjectMode` (пустая строка → production). Обратная совместимость:
  старые проекты без поля `mode` в `.workplace/projects.json` читаются
  как `ModeProduction`; обновление без режима сохраняет прежний.
- `ContextBuilder.BuildForStalkerChat(chatHistory, currentDir)` — лёгкая
  сборка контекста без stage-артефактов: свежие сообщения чата (2/3
  бюджета, последнее сообщение включается всегда) + релевантные файлы
  текущей директории; отчёт — в `LastReport`.
- Агент: `AgentService.SetProjectModeProvider` — в режиме «Сталкер» порог
  автоподтверждения опускается до `RiskSafe` (чтение/поиск — авто,
  запись файлов и shell-команды — с подтверждением); явный порог задаётся
  через `SecurityPolicy.WithAutoApproveRisk` (нулевое значение YAML
  по-прежнему нормализуется в moderate). `context_get` в «Сталкере»
  не требует stage/story-артефактов (`tools.AdvancedDeps.ProjectMode`).
- `cmd/workplace-web`: подключён `AgentService` (набор инструментов,
  провайдер режима `ProjectManager.ActiveMode`, журнал); логирование
  переключения режима (`projects: режим работы изменён`).
- API: режим создаётся/обновляется через `POST/PUT /api/projects`
  (поле `mode`); активный режим отдаётся в `GET /api/state`.
- UI: переключатель «Производственный процесс / Сталкер» в форме проекта,
  бейдж режима в списке и чипе; в «Сталкере» скрывается раздел «Задачи»
  и панели с атрибутом `data-production-only`, остаётся чат.
- Тесты: domain, storage (включая обратную совместимость), app
  (BuildForStalkerChat, ActiveMode), agent (явный порог одобрения),
  tools (context_get в Сталкере), web (API режимов, approval-поведение).

### Добавлено — управление проектами (CRUD)

- Доменная модель `domain.Project` (ID, название, путь к репозиторию,
  описание, флаг активности) и DTO запроса `domain.ProjectRequest`.
- Хранилище `storage.FileProjectStore` — JSON-файл `.workplace/projects.json`
  (интерфейс `ProjectStore`: Create / GetAll / GetByID / Update / Delete /
  SetActive); потокобезопасность (mutex), атомарная запись (tmp + rename),
  генерация ID из названия, метрики `projects.*`.
- Прикладной сервис `app.ProjectManager`: select обновляет SourceDir
  `ContextBuilder` и OutputDir/SourceDir `CodeGenerator` на репозиторий
  выбранного проекта; отсутствующая папка предлагается к инициализации
  (`git init` через `GitManager`); `RestoreActive` восстанавливает рабочие
  директории активного проекта при старте.
- REST API: `GET/POST /api/projects`, `PUT/DELETE /api/projects/{id}`,
  `POST /api/projects/{id}/select`, `POST /api/projects/{id}/init`;
  активный проект отдаётся в `GET /api/state` (`active_project`).
- Веб-интерфейс: кнопка «Проекты» в шапке, модальное окно со списком
  (выбор активного, создание, редактирование, удаление), чип активного
  проекта (`static/projects.js`).
- Тесты: domain, storage (включая конкурентный доступ), app, web API;
  интеграционный smoke-прогон полного цикла CRUD + select/init.
- Интеграция с параллельной реализацией #48/#49: сохранены поле
  `CreatedAt` (проставляется при создании, сохраняется при обновлении)
  и SSE-события `project_created` / `project_updated` / `project_deleted` /
  `project_selected` (Data `{id}`); тесты #49 заменены расширенными.

### Исправлено

- **Веб-интерфейс: восстановлен диалог настроек LLM** в `static/index.html`
  (утрачен при коммите 06e1615 «task tracker UI»; разметка восстановлена из
  674fa80). Без него `app.js` падал при загрузке (`#settings-form` не найден)
  и чат не инициализировался. Все ID, на которые ссылаются `app.js`,
  `tasks.js` и `projects.js`, сверены с разметкой.
- **Покрытие `file_store` доведено до порога CI**: 84.4% → 99.4% (порог 90%).
  Добавлены юнит-тесты `FileStore.UpdateStatuses` (batch-обновление статусов,
  частичные ошибки через `errors.Join`; раньше метод покрывался только
  бенчмарком) и ошибок веток: сбой создания папки блокировок, сбой
  `flock.Lock`, ошибки открытия/чтения головы файла, ошибка полного разбора
  в `ListByStage`.

### Добавлено — шифрование ключа API в `.workplace/llm.json`

- Новый пакет `internal/infrastructure/crypto`: `DeriveKey` (Argon2id:
  time=1, memory=64 MiB, threads=4, keyLen=32), `Encrypt`/`Decrypt`
  (AES-256-GCM, случайный nonce 12 байт хранится вместе с шифротекстом),
  строковые конверты `EncryptString`/`DecryptString` (`enc:v1:` +
  base64(salt || nonce || шифротекст)) и sentinel-ошибка
  `ErrDecryptionFailed`.
- `llm.SaveConfig` шифрует поле `apiKey` перед записью; `llm.LoadConfig`
  и `llm.ReadFileConfig` расшифровывают его при чтении. Файлы с открытым
  ключом читаются без изменений (обратная совместимость) и шифруются при
  следующем сохранении.
- Мастер-пароль — переменная окружения `WORKPLACE_MASTER_PASSWORD`.
  Без неё используется идентификатор машины (`/etc/machine-id`,
  `/var/lib/dbus/machine-id`) с предупреждением в логе; если недоступен
  и он — понятная ошибка вместо шифрования пустым паролем.
- `PUT /api/settings` при неверном мастер-пароле отвечает `422` с кодом
  `decryption_failed` и подсказкой; `workplace-web` при старте с
  нерасшифровываемым файлом печатает подсказку про `WORKPLACE_MASTER_PASSWORD`.
- Юнит-тесты: `crypto/crypto_test.go` (round trip, неверный ключ/пароль,
  повреждение данных), `llm/secret_test.go` (шифрование на диске,
  совместимость с открытым ключом, fallback на идентификатор машины),
  сценарий `decryption_failed` в `web/web_test.go`.

### Удалено — TUI (Bubble Tea): шаг 1 миграции на оконный режим

Приложение переводится в исключительно оконный режим на базе веб-интерфейса
(`internal/web/` + точка входа `cmd/workplace-web`).

- **Makefile**: удалена цель `test-e2e` — e2E-тесты гоняли TUI-бинарник
  `cmd/workplace` в псевдотерминале (`script(1)`).
- **scripts/run.sh**: запускает оконный веб-интерфейс `./cmd/workplace-web`
  вместо TUI `./cmd/workplace`.

Далее по плану (шаг 2): удаление точки входа `cmd/workplace/main.go`,
пакета `internal/ui/` и e2e-тестов TUI, чистка зависимостей Bubble Tea
(`bubbletea`, `lipgloss`, `termenv`) из go.mod/go.sum через `go mod tidy`.

### Добавлено — AI-агент: финальная полировка (AGENT-TEST-01…08)

#### Тесты

- **Интеграционные тесты агента** (`tests/integration/agent_test.go`, тег `integration`):
  семь сценариев ReAct-цикла на настоящих git/shell/ФС с mock LLM (httptest,
  OpenAI wire-format c `tool_calls`): создание файла, рефакторинг кода,
  исправление бага через чтение вывода команды, генерация тестов для функции,
  многошаговая задача (5+ шагов), подтверждение операции пользователем
  (approve/reject) и переполнение контекста с суммаризацией истории.
  Проверка: файлы созданы, коммиты сделаны, сессия сохранена, логи корректны.
- **E2E-тесты TUI** (`tests/e2e/agent_e2e_test.go`, тег `e2e`): реальный
  бинарник `cmd/workplace` запускается в псевдотерминале (`script(1)`),
  команды подаются с клавиатуры, LLM — фейковый сервер. Сценарии: запуск
  агента из чата, подтверждение операции (модалка), отмена `Ctrl+C`,
  просмотр истории сессий. Проверка: UI не зависает.
- **Бенчмарки** (`internal/app/agent/bench_test.go`):
  `BenchmarkAgent_SimpleTask`, `BenchmarkAgent_ComplexTask` (10 шагов),
  `BenchmarkToolExecution`, `BenchmarkMemorySummarization`,
  `BenchmarkContextBuilding`. Целевые показатели: простая задача < 30 с,
  сложная < 2 мин, инструмент < 100 мс (без shell_exec), суммаризация < 5 с.

#### Документация и примеры

- `examples/agent/basic` — программный запуск агента;
- `examples/agent/custom_tool` — собственный инструмент (`agent.Tool`);
- `examples/agent/custom_policy` — политика безопасности, подтверждение
  операций и лимит токенов сессии;
- README: секция «AI-агент» с примерами команд чата;
- `doc/requirements.md`: секция «AI-агент» с ID AGENT-* (включая AGENT-TEST-*);
- `configs/config.example.yaml`: секция `agent` (model, max_iterations,
  security); `configs/workplace.example.env`: блок переменных агента;
- Makefile: цели `test-e2e` и `bench-agent`.

### Миграция

Breaking changes нет — агент **opt-in**: включается командой чата `agent`
или программно через `agent.NewAgent`. Существующие конфигурации
совместимы; новые ключи секции `agent:` необязательны (применяются
значения по умолчанию).

### Известные ограничения

- Требует LLM с поддержкой **function calling** (tool use); модели без
  tool use вернут только текстовые ответы — агент завершится первой же
  итерацией без инструментов.
- Безопасность зависит от конфигурации: при пустом `security.allowed_commands`
  разрешены все shell-команды (кроме blacklist); без `Approval`-колбэка
  операции выше `auto_approve_risk` отклоняются (fail-closed).
- E2E-тесты требуют POSIX (`script(1)`); на Windows — skip.
- Суммаризация истории и извлечение знаний требуют модель, удовлетворяющую
  обычный `Chat` (есть у всех провайдеров проекта).
