# Требования к проекту workplace

> **Версия:** 1.3 · **Дата:** Дни 8–10 (TUI + LLM + Domain + Store + Git + Stage Manager + Context Builder + Code Generator)
> **Статусы требований:** ✅ реализовано · 🚧 в работе · ⏳ запланировано

---

## 1. Общее описание

**workplace** — TUI-приложение на Go (фреймворк [Bubble Tea](https://github.com/charmbracelet/bubbletea)) — рабочее место аналитика/разработчика, которое:

- навигируется по **7 этапам жизненного цикла разработки**: Epic → Requirements → Architecture → Features → Stories → Implementation → Build;
- имеет **чат-панель с LLM** (OpenAI-совместимый API: OpenAI, LM Studio, Ollama) для работы с артефактами каждого этапа;
- хранит **артефакты проекта** (эпики, требования, архитектура, функции, истории) в виде Markdown-файлов с YAML front-matter в папке `.workplace/`;
- управляет **git-репозиторием** проекта через CLI: ветки по этапам, коммиты артефактов, pull request'ы;
- ведёт **жизненный цикл этапов**: Draft → Review → Approved, утверждение из чата командой «утверждаю»;
- **собирает контекст для LLM** из артефактов с учётом лимита токенов и **генерирует код по истории**: LLM → парсинг code blocks → файлы → git-коммит.

### Глоссарий

| Термин | Значение |
|---|---|
| **Этап (Stage)** | Один из 7 пунктов сайдбара — фаза жизненного цикла разработки |
| **Артефакт (Artifact)** | Единица знания проекта: документ одного типа на одном из этапов |
| **Провайдер (LLMProvider)** | Абстракция источника LLM: Chat (целиком) или Stream (по фрагментам) |
| **Front-matter** | YAML-блок `--- ... ---` в начале Markdown-файла с метаданными артефакта |
| **Git Provider (GitProvider)** | Абстракция работы с git-репозиторием поверх CLI (`os/exec`) |
| **Stage Manager** | Прикладной слой: переходы между этапами и их утверждение |
| **Context Builder** | Сборка промпта для LLM из артефактов с обрезкой под лимит токенов |

---

## 2. Функциональные требования

### 2.1. TUI — интерфейс (пакет `internal/ui`)

| ID | Требование | Статус |
|---|---|---|
| TUI-01 | Сайдбар со списком этапов: Epic, Requirements, Architecture, Features, Stories, Implementation, Build | ✅ |
| TUI-02 | Чат-панель: поле ввода + область отображения сообщений | ✅ |
| TUI-03 | Тёмная тема: фон `#2b2b2b`, белый текст `#ffffff`, акцент `#7aa2f7` | ✅ |
| TUI-04 | Навигация: `Tab` — переключение фокуса сайдбар ↔ чат | ✅ |
| TUI-05 | Навигация: `↑`/`↓` (`k`/`j`) — выбор этапа в сайдбаре | ✅ |
| TUI-06 | Выход: `Esc`, `q`, `Ctrl+C` (во время ответа LLM `Ctrl+C` отменяет стриминг, см. TUI-21) | ✅ |
| TUI-07 | Отправка сообщения по `Enter`; `Backspace` — удаление символа (UTF-8 safe) | ✅ |
| TUI-08 | Индикатор «Думаю…» (со спиннером и секундомером) до первого фрагмента ответа | ✅ |
| TUI-09 | Стриминг ответа: текст появляется по фрагментам с курсором `▌` | ✅ |
| TUI-10 | Ошибки LLM отображаются сообщением в чате («⚠ Ошибка: …») | ✅ |
| TUI-11 | История сообщений сохраняется в памяти (в рамках сессии) и уходит в LLM контекстом | ✅ |
| TUI-12 | Стриминг продолжается при переключении фокуса на сайдбар | ✅ |
| TUI-13 | Темы Dark (по умолчанию), Light, High Contrast; переключение `Ctrl+T` и `/theme`; выбор в `.workplace/config.yaml` (`theme`) | ✅ |
| TUI-14 | Горячие клавиши: `Ctrl+S` сохранить артефакт, `Ctrl+Enter` утвердить этап, `Ctrl+B` таск-трекер, `Ctrl+L` очистить чат, `Ctrl+R` перезапустить сборку, `?` справка, `Esc` закрыть окно / выйти | ✅ |
| TUI-15 | Горячие клавиши настраиваются секцией `keybindings` конфига; ошибки (дубликаты, зарезервированные, неизвестные действия) не фатальны — берутся значения по умолчанию | ✅ |
| TUI-16 | Модальная справка: клавиши (с учётом конфига), описание текущего этапа, команды чата `/approve`, `/build`, `/deploy`; прокрутка | ✅ |
| TUI-17 | Статус-бар: текущая ветка Git, модель LLM, тема, индикатор несохранённых изменений | ✅ |
| TUI-18 | Команды чата со слэшем: `/approve`, `/build`, `/deploy`, `/theme`, `/clear`, `/help`, `/retry` | ✅ |
| TUI-19 | Прогресс-бар стриминга `[Стриминг] ████░░░░ 450/1000 токенов (25 ток/сек) · ещё ~22 сек`: число токенов, скорость, оценка времени (если известен максимум `maxTokens`; иначе бегущая полоса без оценки) | ✅ |
| TUI-20 | Статусы: «Думаю…», «Генерирую… (150 токенов, 25 ток/сек)», «Завершено (450 токенов за 18 сек)», «Отменено…», «Стриминг прерван…» | ✅ |
| TUI-21 | `Ctrl+C` во время стриминга отменяет запрос (контекст отменяется, соединение закрывается, уже полученный текст сохраняется); повторный `Ctrl+C` — выход | ✅ |
| TUI-22 | Обрыв стриминга: сообщение об ошибке в чате, полученная часть ответа сохраняется, повтор — `/retry` (`повторить`) без дублирования вопроса | ✅ |
| TUI-23 | Интерфейс не блокируется стримингом: чтение потока в командах bubbletea, перерисовка индикатора по таймеру 200 мс | ✅ |

### 2.1a. Веб-версия (`cmd/workplace-web`, `internal/web`)

| ID | Требование | Статус |
|---|---|---|
| WEB-01 | Запуск `workplace-web` (по умолчанию `127.0.0.1:8080`), интерфейс встроен в бинарник | ✅ |
| WEB-02 | Чат: ответ LLM потоком SSE, прогресс-бар, токены, скорость, оценка времени, статусы | ✅ |
| WEB-03 | Отмена («Стоп», `Esc`) закрывает соединение и отменяет запрос к LLM; повтор без дубля вопроса | ✅ |
| WEB-04 | Окно «Настройки»: endpoint, модель, ключ, лимит токенов, таймаут, температура, системная инструкция, подсчёт токенов; проверка соединения; применение без перезапуска | ✅ |
| WEB-05 | Ключ API не передаётся в браузер; значения из окружения не пишутся в файл; файл `0600` | ✅ |
| WEB-06 | Защита: loopback по умолчанию, проверка Host и Origin, только JSON, CSP, лимит тела | ✅ |
| WEB-07 | Переключатель темы «Авто / Светлая / Тёмная», выбор запоминается в браузере | ✅ |
| WEB-09 | Ответы ассистента отрисовываются как безопасный Markdown (код, списки, заголовки, ссылки; без HTML), у ответа и у блока кода есть кнопка «Копировать» | ✅ |
| WEB-10 | Сворачиваемый блок рассуждений (SSE `reasoning`), статус «Рассуждаю…», кнопка «Продолжить» при `finish=length`, подсказки команд `/cache-stats` и `/clear-cache`, растущее поле ввода | ✅ |
| WEB-11 | Окно настроек: выпадающий список моделей из `POST /api/models` (`GET /v1/models`) | ✅ |
| WEB-08 | История чата сохраняется в файл (`-history`, `0600`, атомарно, до 200 сообщений) и восстанавливается после перезапуска; повреждённый файл не мешает запуску | ✅ |

### 2.2. LLM-клиент (пакет `internal/infrastructure/llm`)

| ID | Требование | Статус |
|---|---|---|
| LLM-01 | Интерфейс `LLMProvider`: `Chat(ctx, messages, opts) (*Response, error)` и `Stream(...) (<-chan StreamChunk, error)` | ✅ |
| LLM-02 | Реализация через OpenAI-совместимый API (`github.com/sashabaranov/go-openai` v1.40.5) | ✅ |
| LLM-03 | Настройка endpoint: OpenAI, LM Studio (`localhost:1234/v1`), Ollama (`localhost:11434/v1`) | ✅ |
| LLM-04 | Настройка API key и модели (Config + переопределение в ChatOptions) | ✅ |
| LLM-05 | Опции запроса: SystemPrompt, Temperature, MaxTokens | ✅ |
| LLM-06 | Классификация ошибок: `ErrTimeout`, `ErrNetwork`, ошибки API (`*openai.APIError`), отмена контекста | ✅ |
| LLM-07 | Конфигурация: JSON-файл + переменные окружения; приоритет env > файл > дефолты | ✅ |
| LLM-08 | Таймаут HTTP-запросов настраивается (`timeoutSeconds`); для `Stream` он действует на ожидание заголовков ответа, а не на всё чтение потока | ✅ |
| LLM-10 | Рассуждения модели: `reasoning_content` и теги `<think>` отделяются от ответа (`StreamChunk.Reasoning`, `Response.Reasoning`), не попадают в историю, кэш и повторные запросы; пустой ответ с `finish_reason=length` — ошибка `ErrLimitExhausted` с подсказкой | ✅ |
| LLM-11 | Список моделей сервера (`ModelLister`, `GET /v1/models`); для локальных адресов таймаут по умолчанию 5 минут; для o1/o3/o4 лимит передаётся как `max_completion_tokens` | ✅ |
| LLM-09 | `maxTokens` (JSON) / `WORKPLACE_LLM_MAX_TOKENS` — лимит ответа по умолчанию, он же знаменатель прогресс-бара | ✅ |
| LLM-10 | `ChatOptions.StreamUsage` → `stream_options.include_usage`; точное число токенов приходит в `StreamChunk.Usage` (по умолчанию выключено) | ✅ |
| LLM-11 | Отмена контекста закрывает HTTP-соединение и канал `Stream` | ✅ |
| LLM-12 | Настройки `systemPrompt`, `temperature`, `streamUsage` (`WORKPLACE_LLM_STREAM_USAGE`) в конфиге; `Config.Validate`, `SaveConfig` (атомарно, `0600`) | ✅ |

### 2.3. Domain-модели (пакет `internal/domain`)

| ID | Требование | Статус |
|---|---|---|
| DOM-01 | Сущность `Artifact`: ID, Type, Title, Status, Metadata (`map[string]string`), Content | ✅ |
| DOM-02 | Типы артефактов: epic, requirement, architecture, feature, story | ✅ |
| DOM-03 | Статусы: draft, review, approved (используются и для этапов, и для артефактов) | ✅ |
| DOM-04 | Этапы (`Stage`): 7 стадий + `ParseStage` (регистронезависимый разбор) | ✅ |
| DOM-05 | Маппинг тип → этап: `StageForType(ArtifactType) (Stage, error)` | ✅ |
| DOM-06 | Валидация артефакта: обязательные поля + допустимость типа/статуса | ✅ |

### 2.4. Artifact Store (пакет `internal/infrastructure/storage`)

| ID | Требование | Статус |
|---|---|---|
| STR-01 | Интерфейс `ArtifactStore`: Save, Load, UpdateStatus, ListByStage | ✅ |
| STR-02 | Формат хранения: Markdown + YAML front-matter (`id`, `type`, `status`, `title` + произвольная метадата) | ✅ |
| STR-03 | Хранение в папке `.workplace/`: каждый артефакт — файл `<id>.md` | ✅ |
| STR-04 | Парсинг front-matter: известные поля → структура, неизвестные → Metadata; снятие кавычек значений | ✅ |
| STR-05 | Сериализация детерминирована (метадата сортируется по ключам) | ✅ |
| STR-06 | `Load` несуществующего артефакта → ошибка с `errors.Is(err, ErrNotFound)` | ✅ |
| STR-07 | `ListByStage`: фильтр по этапу через тип артефакта, сортировка по ID; пустое хранилище → пустой список | ✅ |
| STR-08 | Защита от path traversal в ID (`sanitizeID`) | ✅ |
| STR-09 | Значения front-matter однострочные: переводы строк в заголовке и метаданных заменяются пробелом, чтобы нельзя было подменить служебные поля (например, `status`) | ✅ |
| STR-10 | Ключи метаданных `id`, `type`, `status`, `title`, пустые и содержащие `:` или перевод строки отклоняются при сохранении | ✅ |
| STR-11 | Файлы с переводами строк CRLF читаются как LF | ✅ |

### 2.5. Git Manager (пакет `internal/infrastructure/git`)

| ID | Требование | Статус |
|---|---|---|
| GIT-01 | Интерфейс `GitProvider`: Init, CreateBranch, Checkout, Commit, CreatePullRequest, GetCurrentBranch | ✅ |
| GIT-02 | Реализация через git CLI (`os/exec`), все команды выполняются в директории репозитория | ✅ |
| GIT-03 | `Init()` — инициализация репозитория (идемпотентна) + настройка автора коммитов | ✅ |
| GIT-04 | `CreateBranch(name)` — создание ветки с переключением (`git checkout -b`) | ✅ |
| GIT-05 | `Checkout(branch)` — переключение на существующую ветку | ✅ |
| GIT-06 | `Commit(message, files)` — `git add -- <files>` + `git commit -m`; валидация пустого сообщения | ✅ |
| GIT-07 | `CreatePullRequest(title, body, source, target)` — через GitHub CLI (`gh pr create`), парсинг номера и URL | ✅ |
| GIT-08 | `GetCurrentBranch()` — имя текущей ветки | ✅ |
| GIT-09 | Классификация ошибок: `ErrGitNotFound`, `ErrNothingToCommit`, конфликт слияния, `ErrGHNotFound` | ✅ |
| GIT-10 | Логирование команд через хук `SetLogger(func(cmd string))` | ✅ |

### 2.6. Stage Manager (пакет `internal/app`)

| ID | Требование | Статус |
|---|---|---|
| SM-01 | Stage Manager — прикладной слой переходов между этапами (интеграция Artifact Store + Git Manager) | ✅ |
| SM-02 | Цепочка этапов: Epic → … → Build; статусы Draft → Review → Approved | ✅ |
| SM-03 | `CanTransition(from, to)` — только соседние этапы; прямой переход лишь если исходный Approved; обратный разрешён всегда | ✅ |
| SM-04 | `Transition(stage, status)` — установка статуса этапа с валидацией | ✅ |
| SM-05 | Утверждение текущего этапа: артефакты этапа помечаются Approved в ArtifactStore | ✅ |
| SM-06 | При утверждении — git-коммит «Approve \\<stage\\>» с файлами `.workplace/<id>.md` | ✅ |
| SM-07 | После утверждения текущего этапа — переход на следующий (последний остаётся) | ✅ |
| SM-08 | `GetCurrentStage()` / `GetStageStatus(stage)` / `Statuses()` — состояние для UI | ✅ |
| SM-09 | Зависимости через узкие интерфейсы (`artifactStorer`, `gitCommitter`) — структурная подмена FileStore/GitManager и моков | ✅ |
| SM-10 | Команда «утверждаю» в чате → `Transition(currentStage, Approved)`; результат/ошибка — служебное сообщение в чате | ✅ |
| SM-11 | Сайдбар отображает статусы этапов: ○ draft, ◑ review, ✓ approved | ✅ |
| SM-12 | Потокобезопасность: состояние защищено `sync.RWMutex` (TUI и веб читают его из разных горутин); проверяется `go test -race` | ✅ |
| SM-13 | Откат: при сбое чтения артефактов, утверждения артефакта или git-коммита статус этапа возвращается к прежнему, текущий этап не продвигается | ✅ |

### 2.7. Context Builder (пакет `internal/app`)

| ID | Требование | Статус |
|---|---|---|
| CTX-01 | `BuildForStage(stage) ([]Message, error)` — системный промпт + все артефакты этапа | ✅ |
| CTX-02 | `BuildForStory(storyID) ([]Message, error)` — контекст реализации истории: Story + Architecture + Requirements + исходный код (если задан) | ✅ |
| CTX-03 | Валидация: артефакт по ID должен быть историей (тип story), иначе ошибка | ✅ |
| CTX-04 | Учёт лимита токенов (`SetMaxTokens`, дефолт 8000): обрезка секций с наименьшим приоритетом; приоритет **Story > Architecture > Requirements > Source** | ✅ |
| CTX-05 | Оценка токенов — консервативная эвристика (1 руна ≈ 1 токен); исходный код — `*.go` из `SetSourceDir`, максимум 20 файлов | ✅ |
| CTX-06 | `BuildForStory(id, ContextOptions{MaxTokens, Priority})`: бюджет раздаётся по приоритету; история не обрезается, при невозможности вернуть её целиком — `ErrStoryTooLarge`; итоговый контекст не превышает `MaxTokens` | ✅ |
| CTX-07 | Обрезка Architecture/Requirements: целиком → краткое содержание (заголовки + первый абзац) → жёсткая обрезка | ✅ |
| CTX-08 | Релевантность файлов: `GetRelevantFiles` находит упомянутые в истории файлы; они включаются первыми, остальные обрезаются/пропускаются | ✅ |
| CTX-09 | Подключаемый `Tokenizer`; кэш токенов файлов с инвалидацией по (mtime, размер); `LastReport` описывает режимы обрезки | ✅ |

### 2.8. Code Generator (пакет `internal/app`)

| ID | Требование | Статус |
|---|---|---|
| CG-01 | `GenerateCode(storyID) error` — полный цикл: контекст → LLM → парсинг → файлы → git-коммит | ✅ |
| CG-02 | Запрос к LLM через узкий интерфейс `codeLLM` (метод Chat); инструкция генерации — финальное сообщение промпта | ✅ |
| CG-03 | Парсинг ответа: извлечение fenced code blocks любого поддерживаемого языка (` ```go `, ` ```python `, ` ```ts ` …, а также ` ``` ` без тега); блоки с посторонним тегом (bash, json) без имени файла пропускаются | ✅ |
| CG-04 | Имя файла из директивы «`// filename: X`» в первых строках блока (директива удаляется из тела); директива допустима и в виде «`# filename: X`» (Python) или «`/* filename: X */`»; без директивы — `generated_N` с расширением языка | ✅ |
| CG-05 | Запись файлов в проект (`SetOutputDir`, дефолт `.`), автосоздание поддиректорий; защита от path traversal (`safeJoin`: абсолютные пути и `..` запрещены) | ✅ |
| CG-06 | Git-коммит «feat(storyID): generated code» с путями созданных файлов | ✅ |

### 2.8a. Поддержка языков программирования (Day 19)

| ID | Требование | Статус |
|---|---|---|
| LANG-01 | Поддерживаемые языки (`domain.Language`): Go, Python, JavaScript, TypeScript, Java, Rust; `ParseLanguage` понимает алиасы (`js`, `ts`, `py`, `golang`, `rs`) | ✅ |
| LANG-02 | `domain.DetectLanguage(dir)`: `go.mod` → Go; `package.json` → JavaScript (с `tsconfig.json` → TypeScript); `requirements.txt` / `pyproject.toml` → Python; `pom.xml` / `build.gradle` → Java; `Cargo.toml` → Rust; без маркеров — по преобладающим расширениям, иначе язык не определён | ✅ |
| LANG-03 | Конфигурация проекта в `.workplace/config.yaml`: `language`, `framework`, `test_framework`, `validate` (`app.LoadProjectConfig`); приоритет: файл → автоопределение → Go. Ключи `theme` и `keybindings` по-прежнему читает пакет `ui` | ✅ |
| LANG-04 | Промпт на язык (`llm.CodePrompt`): роль, лучшие практики, стиль, фреймворки, пример кода и формат ответа с директивой `filename` в синтаксисе комментариев языка | ✅ |
| LANG-05 | `NewCodeGenerator(llm, store, git, config ...ProjectConfig)`: без конфигурации — Go (обратная совместимость); контекст берёт исходники с расширениями выбранного языка | ✅ |
| LANG-06 | После записи файлов, до коммита, запускаются форматтеры и линтеры (`CodeValidator`): Go — `gofmt`, `go vet`; Python — `black`, `flake8`; JS/TS — `prettier`, `eslint`; Rust — `rustfmt`, `cargo clippy`; для Java шагов нет | ✅ |
| LANG-07 | Отсутствующий инструмент (в PATH и `node_modules/.bin`) или условие (`go.mod`, `Cargo.toml`) — шаг `skipped`, не ошибка; замечания линтера не прерывают генерацию, отчёт доступен через `LastReport()`; проверку отключает `validate: false` | ✅ |

### 2.x Кэширование ответов LLM (день 20)

| ID | Требование | Статус |
|---|---|---|
| CACHE-01 | `NewLLMClient(config, NewCache(".workplace/cache/llm"))`: `Chat` и `Stream` сначала смотрят в кэш; ключ — SHA-256 от промпта (сообщения), модели, системного промпта, температуры и `max_tokens` | ✅ |
| CACHE-02 | Запись хранится в `{hash}.json`: `prompt`, `response`, `timestamp`, `tokens_used` (плюс модель, теги, `finish_reason`); запись атомарная (временный файл + rename) | ✅ |
| CACHE-03 | Инвалидация по времени: TTL (по умолчанию 24h); просроченная запись удаляется при чтении | ✅ |
| CACHE-04 | Инвалидация по артефактам: `app.ArtifactCacheSync` считает отпечаток артефактов каждого этапа; изменился этап — недействительны записи этого этапа и всех следующих (изменили Requirements → кэш Story сброшен) | ✅ |
| CACHE-05 | Ручная очистка: `/clear-cache` (TUI и веб-чат), `POST /api/cache/clear` | ✅ |
| CACHE-06 | Настройки в `.workplace/config.yaml`: `cache: {enabled: true, ttl: 24h, max_size: 100MB}`; при превышении `max_size` вытесняются самые старые записи | ✅ |
| CACHE-07 | Статистика: попадания, промахи, hit ratio, сэкономленные токены, число записей и размер; `/cache-stats`, `GET /api/cache/stats`; счётчики переживают перезапуск (`stats.json`) | ✅ |
| CACHE-08 | В кэш не попадают ошибки и оборванные ответы (`finish_reason=length`); `/retry` обходит кэш; попадание в потоковом режиме воспроизводится чанками с пометкой «ответ из кэша» | ✅ |
| CACHE-09 | В ключ входит адрес сервера; ответ запасной модели или после обрезки контекста не кэшируется; отпечаток артефактов не зависит от статуса | ✅ |
| CACHE-10 | Статистика сбрасывается на диск отложенно (2 с и при закрытии) с объединением приращений; просроченные записи удаляются при открытии и при вытеснении; ошибка одного поля `cache:` не сбрасывает остальные | ✅ |

### 2.x Retry и обработка ошибок LLM (день 21)

| ID | Требование | Статус |
|---|---|---|
| RETRY-01 | Повтор при таймауте, сетевой ошибке, 429 и 5xx; не более `max_attempts` (3) попыток; задержка экспоненциальная 1s, 2s, 4s, 8s, не больше `max_delay`; настройка `llm.retry` в `.workplace/config.yaml` | ✅ |
| RETRY-02 | При 429 ждём `Retry-After` (секунды или HTTP-дата; не дольше 2 минут), пользователь видит «Превышен лимит, ждем X секунд»; исчерпанная квота (`insufficient_quota`) не повторяется | ✅ |
| RETRY-03 | При 400 «контекст слишком велик» история автоматически обрезается (старые сообщения, системное и последнее остаются), запрос повторяется, пользователь видит «Контекст обрезан до X токенов» | ✅ |
| RETRY-04 | Запасная модель: `llm: {model: gpt-4, fallback_model: gpt-3.5-turbo}`; переключение после исчерпания попыток или при `model_not_found` | ✅ |
| RETRY-05 | Все ошибки, повторы, обрезки и переключения моделей пишутся в `.workplace/logs/llm.log` (ключи `sk-...` маскируются, права 0600) | ✅ |
| RETRY-06 | Статус повторов виден в TUI (строка под прогресс-баром) и в вебе (SSE-событие `status`); ошибки 400/401/403 не повторяются, отмена прерывает ожидание | ✅ |
| RETRY-07 | 404 без упоминания модели не вызывает переключения на запасную модель; журнал маскирует токены шире (`Bearer`, GitHub, Slack, `api_key=`) и обрезает текст ошибки | ✅ |
| RETRY-08 | Веб: `llm.model` из `config.yaml` показывается как действующая и блокирует поле модели; проверка соединения идёт мимо кэша | ✅ |


---

## 3. Нефункциональные требования

| ID | Требование | Статус |
|---|---|---|
| NFR-01 | Язык: Go ≥ 1.21; минимальные зависимости (bubbletea, lipgloss, go-openai, yaml.v3, testify); git — только через CLI | ✅ |
| NFR-02 | Слоистая архитектура: `domain` не зависит ни от чего; `app` зависит только от `domain` (+ типы llm.Message); UI зависит от интерфейсов, а не реализаций | ✅ |
| NFR-03 | Тестируемость: моки через узкие интерфейсы (`mockLLMClient`, `mockStore`, `mockGit`, `mockCodeLLM`), HTTP-моки через `httptest`, файловые/git-тесты через `t.TempDir()` | ✅ |
| NFR-04 | Интеграционные тесты LLM пропускаются без `OPENAI_API_KEY`; git-тесты — без установленного git (`t.Skip`) | ✅ |
| NFR-05 | Комментарии в коде и документации — на русском языке | ✅ |
| NFR-06 | Корректная работа с UTF-8 (обработка рун при backspace, оценка токенов по рунам) | ✅ |
| NFR-07 | Безопасность записи файлов из ответа LLM: `safeJoin` против path traversal | ✅ |

---

## 4. Архитектура

```
cmd/
├── workplace/main.go        — точка входа TUI (флаг -config, загрузка конфига LLM)
└── llmdemo/main.go          — CLI-демо LLM-клиента (потоковый вывод)

scripts/
├── run.sh                   — запуск приложения локально (tidy + build + run)
└── test.sh                  — прогон всех тестов

internal/
├── domain/                  — доменный слой (без зависимостей от инфраструктуры)
│   ├── artifact.go          — Artifact, ArtifactType, Status, валидация
│   └── stage.go             — Stage, AllStages, ParseStage, StageForType
├── app/                     — прикладной слой
│   ├── stage_manager.go     — Stage Manager: переходы этапов, утверждение
│   ├── context_builder.go   — Context Builder: промпты из артефактов + лимит токенов
│   └── code_generator.go    — Code Generator: LLM → code blocks → файлы → commit
├── ui/                      — presentation-слой (bubbletea)
│   ├── app.go               — корневая модель, маршрутизация сообщений, «утверждаю»
│   ├── sidebar.go           — сайдбар этапов с иконками статусов
│   └── chat.go              — чат-панель + интеграция LLM (стриминг через tea.Cmd)
└── infrastructure/
    ├── llm/                 — LLM-клиент (provider/client/config)
    ├── storage/             — хранилище артефактов (store/markdown/file_store)
    └── git/                 — менеджер репозитория (provider/manager)
```

### Ключевые точки интеграции

- **UI → LLM:** `ChatModel.SendMessage` возвращает `tea.Cmd`, доставляющий по одному `llmChunkMsg` на фрагмент; чанки обрабатываются независимо от фокуса.
- **Storage → Domain:** `FileStore.ListByStage` фильтрует артефакты через `domain.StageForType`.
- **Git → Storage:** `.workplace/` внутри репозитория — коммиты версионируют знание проекта.
- **Stage Manager → Store + Git:** утверждение этапа = approved-статусы артефактов + коммит «Approve \\<stage\\>».
- **UI → Stage Manager:** статусы в сайдбаре из `Statuses()`; Enter с «утверждаю» перехватывается в `App.Update`.
- **Code Generator → Context Builder + LLM + Git:** история → контекст (Story/Architecture/Requirements/Source) → Chat → parse code blocks → файлы на диск → коммит «feat(storyID): generated code».

---

## 5. Конфигурация и запуск

### Переменные окружения (наивысший приоритет)

| Переменная | Назначение | Пример |
|---|---|---|
| `WORKPLACE_LLM_ENDPOINT` | Базовый URL API | `http://localhost:1234/v1` |
| `WORKPLACE_LLM_API_KEY` | Ключ API | `sk-...` / `lm-studio` |
| `WORKPLACE_LLM_MODEL` | Модель по умолчанию | `gpt-3.5-turbo` |

### JSON-файл (`-config <path>`)

```json
{
  "endpoint": "http://localhost:1234/v1",
  "apiKey": "lm-studio",
  "model": "local-model",
  "timeoutSeconds": 120
}
```

### Значения по умолчанию

| Параметр | Дефолт |
|---|---|
| Endpoint | `https://api.openai.com/v1` |
| Модель | `gpt-3.5-turbo` |
| Таймаут | 60 секунд |
| Лимит токенов контекста (ContextBuilder) | 8000 |

### Git Manager и Stage Manager

| Параметр | Значение |
|---|---|
| Путь к репозиторию (git) | текущая директория запуска TUI (`.`) |
| Папка артефактов | `.workplace/` (`StageManager.SetArtifactsDir`) |
| Директория сгенерированного кода | `.` (`CodeGenerator.SetOutputDir`) |
| Автор коммитов (если не задан) | `workplace <workplace@localhost>` — локально в репозитории |
| Зависимость для PR | GitHub CLI (`gh`), авторизованный через `gh auth login` |

### Скрипты локального запуска

```bash
chmod +x scripts/*.sh        # один раз (или запускать через bash)

./scripts/run.sh             # OpenAI: WORKPLACE_LLM_API_KEY=sk-... ./scripts/run.sh
./scripts/run.sh -config configs/llm-studio.example.json   # LM Studio / Ollama
./scripts/test.sh            # все тесты
```

Скрипты сами делают `go mod tidy` при отсутствии `go.sum`, проверяют компиляцию и запускают приложение/тесты из корня репозитория.

---

## 6. Тесты и критерии приёмки

### Запуск

```bash
./scripts/test.sh                                       # все тесты
OPENAI_API_KEY=sk-... go test -v ./internal/infrastructure/llm/   # + интеграционные LLM
go test -v ./internal/app/                              # Stage Manager + Context Builder + Code Generator
make test-race                                          # с детектором гонок
make test-cover-modules                                 # пороги покрытия по core-модулям
make test-ci                                            # gofmt + vet + race + покрытие + пороги (как в CI)
```

Подробно о тестах, моках и фикстурах — в [doc/testing.md](testing.md).

### Покрытие тестами

| Пакет | Тесты | Что проверяют |
|---|---|---|
| `internal/ui` | 7 | инициализация App, навигация, отправка сообщений, стриминг на моке, ошибки LLM в чате, пустое сообщение, история сессии |
| `internal/app` | 21 | **Stage Manager (8):** переходы + git-коммит «Approve epic», запрет пропуска, требование Approved, обратный переход, Review без продвижения, все этапы подряд, невалидные аргументы, статусы для сайдбара. **Context Builder (6):** контекст истории, этап, история не найдена, не-история, лимит токенов (приоритет обрезки), исходный код. **Code Generator (7):** полный цикл генерации (файлы + коммит + контекст), нет code blocks, ошибка LLM, история не найдена, парсинг блоков и директив filename, safeJoin |
| `internal/infrastructure/llm` | 8 | Chat/Stream на httptest-моках, таймаут → `ErrTimeout`, 401 → код API, конфиг; 2 интеграционных (со skip) |
| `internal/infrastructure/storage` | 9 | Save/Load, front-matter, парсинг YAML, UpdateStatus, ListByStage, ErrNotFound, валидация |
| `internal/infrastructure/git` | 9 | init, ветки/коммиты через `git log`, ошибки (not found, nothing-to-commit), логирование, URL PR |
| `internal/app/mocks`, `internal/testutil`, `internal/testdata` | — | моки testify, фабрики артефактов и фикстуры (день 22); см. [doc/testing.md](testing.md) |
| `internal/domain` | — | покрывается косвенно через storage/app/ui-тесты |

### Критерии успеха (сводно)

- [x] TUI компилируется и запускается; сайдбар + чат видны; навигация работает
- [x] Сообщение в чате уходит в LLM, ответ стримится по фрагментам; ошибки — в чате
- [x] Клиент работает с OpenAI и локальными LM Studio / Ollama
- [x] Артефакты сохраняются/загружаются как Markdown + YAML front-matter
- [x] Git: init, ветки, коммиты, переключения; ошибки классифицируются
- [x] Переходы этапов работают; этап нельзя пропустить; утверждение = git-коммит
- [x] UI обновляется: статусы в сайдбаре, команда «утверждаю» из чата
- [x] Контекст собирается из артефактов (Story/Architecture/Requirements/Source)
- [x] Лимиты токенов учитываются: обрезка по приоритету Story > Architecture > Requirements
- [x] Код генерируется через LLM, файлы записываются в проект, git-коммит делается автоматически
- [x] Документация в `doc/` обновлена; скрипты локального запуска готовы

---

## 7. Дорожная карта (⏳ запланировано)

| ID | Требование | Приоритет |
|---|---|---|
| ROAD-01 | Команда чата «генерируй код» → `CodeGenerator.GenerateCode` для выбранной истории + прогресс в чате | высокий |
| ROAD-02 | Отображение списка артефактов этапа в сайдбаре (вложенный список под этапом) | высокий |
| ROAD-03 | Ветки git на этап + создание PR через TUI (Commit при утверждении уже есть — SM-06) | высокий |
| ROAD-04 | Системные промпты на каждый этап (роль LLM: «архитектор», «аналитик» и т.д.) | средний |
| ROAD-06 | Команды чата: «на ревью» (Review), список этапов, помощь; Apply сгенерированного кода с подтверждением | средний |
| ROAD-07 | Точная токенизация контекста (tiktoken-подобная оценка вместо рунической) | низкий |
| ROAD-08 | Связи между артефактами (story → feature → epic) через Metadata | низкий |
| ROAD-09 | CI: `go build` + `go test` + `golangci-lint` на каждый пуш | средний |

---

## 8. История версий

| День | Что сделано |
|---|---|
| **1** | Каркас TUI: bubbletea, сайдбар этапов, чат-панель, тёмная тема, навигация |
| **2** | LLM-клиент: `LLMProvider`, реализация на go-openai, Chat + Stream, конфиг JSON/env, обработка ошибок |
| **3** | Интеграция LLM в TUI: отправка сообщений, стриминг, индикатор загрузки, ошибки в чате, история сессии |
| **4** | Domain-модели (Artifact, Stage) и Artifact Store (Markdown + YAML front-matter, `.workplace/`) |
| **5** | Git Manager: `GitProvider`, реализация через git CLI, ветки/коммиты/PR, классификация ошибок, логирование |
| **6–7** | Stage Manager: переходы этапов, утверждение с git-коммита; статусы в сайдбаре, команда «утверждаю» в чате |
| **8–10** | Context Builder (контекст из артефактов + лимит токенов по приоритету) и Code Generator (LLM → code blocks → файлы → git-коммит); скрипты локального запуска |
| **19** | Поддержка языков программирования: `domain.Language` и автоопределение, промпты на язык, `ProjectConfig` в `.workplace/config.yaml`, линтеры после генерации |
| **20–21** | Кэш ответов LLM (хэш промпта, TTL, инвалидация по артефактам, `/cache-stats`, `/clear-cache`) и retry: экспоненциальная задержка, `Retry-After`, обрезка контекста, запасная модель, журнал `.workplace/logs/llm.log` |
| **20–21 (аудит)** | Исправления по аудиту: ответы запасной модели и оборванные ответы не кэшируются, адрес сервера в ключе, отложенная статистика с объединением, очистка просроченных записей, широкая маскировка секретов, согласование веб-настроек с `config.yaml`, `.gitignore` для кэша и журнала |
| **22 (тесты)** | Unit-тесты core-логики: моки testify (`internal/app/mocks`), `internal/testutil`, фикстуры `internal/testdata`, таблицы переходов Stage Manager, приоритеты обрезки Context Builder, разбор ответов LLM, ошибки файловой системы FileStore; откат статуса и RWMutex в Stage Manager; защита front-matter от подмены полей и чтение CRLF; Makefile, пороги покрытия (`scripts/check_coverage.sh`), CI `.github/workflows/test.yml` (`doc/testing.md`) |
| **22** | LM Studio и рассуждения моделей: `reasoning_content` и `</think>

Продолжаю — пушу финальную партию файлов: исправленный пример `custom_policy.go`, обновлённые README.md и doc/requirements.md. Отправлю их отдельно, чтобы не упереться в размер ответа:
<|end|>

<function_calls>
<invoke name=
| **23 (интеграционные тесты)** | `tests/integration` (тег `integration`): настоящие git, хранилища и shell, LLM — `httptest`; `make test-integration`, шаг в CI; «нечего коммитить» больше не ошибка этапа и генерации (`doc/testing.md`) |
| **26 (MCP Gateway)** | `internal/infrastructure/mcp`: клиенты Jira и Confluence (`ResourceProvider`/`ToolProvider`/`MCPClient`), конфиг `mcp` в `config.yaml` с токенами из окружения, retry и таймаут 5 с, конвертер HTML в Markdown; Context Builder подмешивает внешнее содержимое по `external_id`/`external_url` с откатом на локальную копию; истории создаются в Jira при утверждении этапа Stories (`doc/mcp.md`) |
| **27 (статусы в Jira)** | Синхронизация статусов историй трекер → Jira: `external_id`/`external_url` в истории, `status_map`, `Jira.PushStatus`, идемпотентный `UpdateTaskStatus`, фоновая очередь `StatusSync` (последний статус побеждает, сбой Jira не откатывает трекер), журнал `.workplace/logs/mcp.log` (`doc/mcp.md`) |
| **28 (MCP-шлюз)** | Клиент `mcp-gateway` (`mcp.gateway`): initialize, `tools/list`, `tools/call` по Streamable HTTP (JSON и SSE), Bearer из окружения, повторы и таймаут; команды чата `mcp tools` и `mcp call` (`doc/mcp.md`) |
| **30 (качество агента)** | Финальная полировка AI-агента: интеграционные тесты ReAct-цикла (7 сценариев, `tests/integration/agent_test.go`), E2E TUI через `script(1)` (`tests/e2e`, `make test-e2e`), бенчмарки ядра (`make bench-agent`), примеры `examples/agent/`, CHANGELOG.md, секция AGENT-* (включая AGENT-TEST-01…08) и конфиги (`doc/agent.md`) |

---

## 9. AI-агент (AGENT-*)

Агент с ReAct-циклом (reason → act → observe) поверх Function Calling — пакет `internal/app/agent`. Запускается командой чата «agent <задача>» или программно через `agent.NewAgent`; **opt-in** (отключён по умолчанию). Требует LLM с поддержкой tool use.

Подробная документация: [agent.md](agent.md) · [agent-tools.md](agent-tools.md) · [agent-security.md](agent-security.md) · [agent-memory.md](agent-memory.md) · [agent-ui.md](agent-ui.md).

### 9.1. Ядро и инструменты

| ID | Требование | Статус |
|---|---|---|
| AGENT-01 | ReAct-цикл: сборка контекста → `ChatWithTools` → выполнение tool_call'ов → результаты как observations; лимит итераций; отмена через context на границе каждой итерации | ✅ |
| AGENT-02 | Реестр инструментов: snake_case-имена, валидация (nil, дубликаты, зарезервированное `attempt_completion`), детерминированный порядок, потокобезопасность | ✅ |
| AGENT-03 | Файловые инструменты: `file_read` (offset/limit, обрезка больших файлов), `file_write` (SafeJoin против path traversal) | ✅ |
| AGENT-GIT-01…04 | `git_status` / `git_diff` / `git_log` через shell; `git_commit` через GitManager с валидацией путей и хэшем в ответе | ✅ |
| AGENT-SHELL-01 | `shell_exec`: выполнение команд с таймаутом, лимитом вывода и whitelist базовых команд | ✅ |
| AGENT-THINK-01 | Инструмент `think`: явное рассуждение агента без побочных эффектов | ✅ |
| AGENT-COMP-01 | Встроенный `attempt_completion`: финальный ответ + `files_changed` в результате | ✅ |
| AGENT-MCP-01 | `mcp_call`: вызов инструментов MCP-шлюза с whitelist серверов | ✅ |

### 9.2. Безопасность (AGENT-SEC)

| ID | Требование | Статус |
|---|---|---|
| AGENT-SEC-01 | Классификация риска операций: safe → moderate → high → critical; неизвестный инструмент — high; опасные shell-паттерны (`rm -rf /`, `push --force`, `curl\|sh`, `dd of=/dev/`) повышают риск до critical | ✅ |
| AGENT-SEC-02 | `SecurityPolicy` из секции `agent.security`: `auto_approve_risk`, whitelist/blacklist команд, заблокированные пути, лимиты размера и итераций | ✅ |
| AGENT-SEC-03 | Подтверждение рискованных операций: TUI-модалка / SSE `approval_required`; fail-closed без UI; таймаут 5 минут; отклонение — негативный observation | ✅ |
| AGENT-SEC-04 | Проверка shell-команд по политике: blacklist приоритетнее whitelist; каждый сегмент команды (до и после `\|`, `&&`, `;`) проверяется независимо | ✅ |
| AGENT-SEC-06 | Аудит-лог вызовов инструментов `.workplace/logs/agent-audit.log`: риск, решение подтверждения, длительность, маскировка секретов | ✅ |
| AGENT-SEC-07 | `UsageGuard`: лимиты токенов и стоимости сессии; исчерпан лимит — пауза цикла, `OnUsageLimit` в UI, `AgentResult.UsageLimited` | ✅ |

### 9.3. Память (AGENT-MEM)

| ID | Требование | Статус |
|---|---|---|
| AGENT-MEM-01 | Краткосрочная память: история сессии; суммаризация старой части через LLM при переполнении бюджета (кэш по хэшу) | ✅ |
| AGENT-MEM-02 | Долгосрочная память между сессиями: `FileBasedMemory` (JSON на диске, eviction) и `VectorMemory` (Qdrant + эмбеддинги) | ✅ |
| AGENT-MEM-03 | Инструменты памяти: `memory_store` / `memory_search` / `memory_list` / `memory_delete` / `memory_recall` | ✅ |
| AGENT-MEM-04 | Автоизвлечение знаний после `attempt_completion`: анализ сессии, сохранение фактов в долгосрочную память | ✅ |
| AGENT-MEM-05 | Блок «Вспомни из прошлых сессий» в системном промпте (релевантные записи, лимит токенов) | ✅ |
| AGENT-MEM-06 | Суммаризация длинного вывода инструментов; исключения `file_read`/`artifact_read` — только усечение | ✅ |
| AGENT-MEM-07 | Сборка контекста с лимитами секций: системный промпт, долгосрочная память, контекст проекта, задача | ✅ |

### 9.4. UI-интеграция (AGENT-UI)

| ID | Требование | Статус |
|---|---|---|
| AGENT-UI-01 | Команды чата: «agent <задача>», «agent history», «agent resume <id>» | ✅ |
| AGENT-UI-02 | Панель агента в TUI: мысли, вызовы инструментов с риском, модалка подтверждения (Enter/y — approve, Esc/n — reject), отмена Ctrl+C, статус-бар | ✅ |
| AGENT-UI-03/04 | Веб-API `/api/agent/*` (run/cancel/approve/sessions) и SSE-стрим событий сессии с реплеем буфера | ✅ |
| AGENT-UI-05 | Фронтенд: компоненты AgentChat/Controls/Progress/History/Approval, браузерные уведомления | ✅ |
| AGENT-UI-06 | Сессии в `.workplace/agent-sessions/{id}.json`: задача, итерации, токены, сообщения, шаги | ✅ |
| AGENT-UI-07 | Уведомления: BEL в TUI, Notification API в вебе, webhook (Slack/Telegram) | ✅ |

### 9.5. Тесты, бенчмарки и документация (AGENT-TEST)

| ID | Требование | Статус |
|---|---|---|
| AGENT-TEST-01 | Интеграционные тесты (тег `integration`): 7 сценариев ReAct-цикла на настоящих git/shell/ФС с mock LLM — создание файла, рефакторинг, исправление бага, генерация тестов, многошаговая задача, подтверждение (approve/reject), переполнение контекста | ✅ |
| AGENT-TEST-02 | E2E-тесты TUI (тег `e2e`, `make test-e2e`): реальный бинарник в псевдотерминале `script(1)` — запуск агента из чата, подтверждение операции, отмена Ctrl+C, история сессий; проверка «UI не зависает» | ✅ |
| AGENT-TEST-03 | Бенчмарки (`make bench-agent`): простая задача < 30 с, сложная (10 шагов) < 2 мин, инструмент < 100 мс (без shell_exec), суммаризация < 5 с; сборка контекста | ✅ |
| AGENT-TEST-04 | Документация: `doc/agent.md` (архитектура, конфигурация, примеры), `agent-tools.md`, `agent-security.md`, `agent-memory.md`, `agent-ui.md` | ✅ |
| AGENT-TEST-05 | Примеры `examples/agent/`: basic_usage (программный запуск), custom_tool (собственный инструмент), custom_policy (политика безопасности) + README с командами чата | ✅ |
| AGENT-TEST-06 | Обновление документации: requirements.md (секция 9, AGENT-*), README («AI-агент»), `configs/config.example.yaml` (секция `agent:`), `configs/workplace.example.env` | ✅ |
| AGENT-TEST-07 | Проверка качества: `go vet`, `gofmt -l`, `go test -race`, покрытие `internal/app/agent` > 85%, отсутствие утечек и гонок (pprof, race detector) | ✅ |
| AGENT-TEST-08 | Release notes: `CHANGELOG.md`; миграция — без breaking changes (агент opt-in); известные ограничения: function calling обязателен, безопасность зависит от конфигурации, E2E — POSIX | ✅ |
