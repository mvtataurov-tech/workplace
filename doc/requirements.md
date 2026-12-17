# Требования к проекту workplace

> **Версия:** 1.1 · **Дата:** День 5 (TUI + LLM + Domain + Artifact Store + Git Manager)
> **Статусы требований:** ✅ реализовано · 🚧 в работе · ⏳ запланировано

---

## 1. Общее описание

**workplace** — TUI-приложение на Go (фреймворк [Bubble Tea](https://github.com/charmbracelet/bubbletea)) — рабочее место аналитика/разработчика, которое:

- навигируется по **7 этапам жизненного цикла разработки**: Epic → Requirements → Architecture → Features → Stories → Implementation → Build;
- имеет **чат-панель с LLM** (OpenAI-совместимый API: OpenAI, LM Studio, Ollama) для работы с артефактами каждого этапа;
- хранит **артефакты проекта** (эпики, требования, архитектура, функции, истории) в виде Markdown-файлов с YAML front-matter в папке `.workplace/`;
- управляет **git-репозиторием** проекта через CLI: ветки по этапам, коммиты артефактов, pull request'ы.

### Глоссарий

| Термин | Значение |
|---|---|
| **Этап (Stage)** | Один из 7 пунктов сайдбара — фаза жизненного цикла разработки |
| **Артефакт (Artifact)** | Единица знания проекта: документ одного типа на одном из этапов |
| **Провайдер (LLMProvider)** | Абстракция источника LLM: Chat (целиком) или Stream (по фрагментам) |
| **Front-matter** | YAML-блок `--- ... ---` в начале Markdown-файла с метаданными артефакта |
| **Git Provider (GitProvider)** | Абстракция работы с git-репозиторием поверх CLI (`os/exec`) |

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
| TUI-06 | Выход: `Esc`, `q`, `Ctrl+C` | ✅ |
| TUI-07 | Отправка сообщения по `Enter`; `Backspace` — удаление символа (UTF-8 safe) | ✅ |
| TUI-08 | Индикатор загрузки «AI думает…» до первого фрагмента ответа | ✅ |
| TUI-09 | Стриминг ответа: текст появляется по фрагментам с курсором `▌` | ✅ |
| TUI-10 | Ошибки LLM отображаются сообщением в чате («⚠ Ошибка: …») | ✅ |
| TUI-11 | История сообщений сохраняется в памяти (в рамках сессии) и уходит в LLM контекстом | ✅ |
| TUI-12 | Стриминг продолжается при переключении фокуса на сайдбар | ✅ |

### 2.2. LLM-клиент (пакет `internal/infrastructure/llm`)

| ID | Требование | Статус |
|---|---|---|
| LLM-01 | Интерфейс `LLMProvider`: `Chat(ctx, messages, opts) (*Response, error)` и `Stream(...) (<-chan StreamChunk, error)` | ✅ |
| LLM-02 | Реализация через OpenAI-совместимый API (`github.com/sashabaranov/go-openai` v1.27.0) | ✅ |
| LLM-03 | Настройка endpoint: OpenAI, LM Studio (`localhost:1234/v1`), Ollama (`localhost:11434/v1`) | ✅ |
| LLM-04 | Настройка API key и модели (Config + переопределение в ChatOptions) | ✅ |
| LLM-05 | Опции запроса: SystemPrompt, Temperature, MaxTokens | ✅ |
| LLM-06 | Классификация ошибок: `ErrTimeout`, `ErrNetwork`, ошибки API (`*openai.APIError`), отмена контекста | ✅ |
| LLM-07 | Конфигурация: JSON-файл + переменные окружения (`WORKPLACE_LLM_ENDPOINT/API_KEY/MODEL`); приоритет env > файл > дефолты | ✅ |
| LLM-08 | Таймаут HTTP-запросов настраивается (`timeoutSeconds`) | ✅ |

### 2.3. Domain-модели (пакет `internal/domain`)

| ID | Требование | Статус |
|---|---|---|
| DOM-01 | Сущность `Artifact`: ID, Type, Title, Status, Metadata (`map[string]string`), Content | ✅ |
| DOM-02 | Типы артефактов: epic, requirement, architecture, feature, story | ✅ |
| DOM-03 | Статусы: draft, review, approved | ✅ |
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
| STR-05 | Сериализация детерминирована (метадата сортируется по ключам — удобно для diff) | ✅ |
| STR-06 | `Load` несуществующего артефакта → ошибка с `errors.Is(err, ErrNotFound)` | ✅ |
| STR-07 | `ListByStage`: фильтр по этапу через тип артефакта, сортировка по ID; пустое хранилище → пустой список | ✅ |
| STR-08 | Защита от path traversal в ID (`sanitizeID`) | ✅ |

### 2.5. Git Manager (пакет `internal/infrastructure/git`)

| ID | Требование | Статус |
|---|---|---|
| GIT-01 | Интерфейс `GitProvider`: Init, CreateBranch, Checkout, Commit, CreatePullRequest, GetCurrentBranch | ✅ |
| GIT-02 | Реализация через git CLI (`os/exec`), все команды выполняются в директории репозитория | ✅ |
| GIT-03 | `Init()` — инициализация репозитория (идемпотентна) + настройка автора коммитов | ✅ |
| GIT-04 | `CreateBranch(name)` — создание ветки с переключением (`git checkout -b`) | ✅ |
| GIT-05 | `Checkout(branch)` — переключение на существующую ветку | ✅ |
| GIT-06 | `Commit(message, files)` — `git add -- <files>` + `git commit -m`; валидация пустого сообщения; `--` защита от файлов с дефисом | ✅ |
| GIT-07 | `CreatePullRequest(title, body, source, target)` — через GitHub CLI (`gh pr create`), парсинг номера и URL из ответа | ✅ |
| GIT-08 | `GetCurrentBranch()` — имя текущей ветки (`git rev-parse --abbrev-ref HEAD`) | ✅ |
| GIT-09 | Классификация ошибок: `ErrGitNotFound` (нет в PATH), `ErrNothingToCommit`, конфликт слияния, `ErrGHNotFound`; stderr включается в сообщение | ✅ |
| GIT-10 | Логирование команд через хук `SetLogger(func(cmd string))` — все git/gh-команды видны для отладки и TUI | ✅ |

---

## 3. Нефункциональные требования

| ID | Требование | Статус |
|---|---|---|
| NFR-01 | Язык: Go ≥ 1.21; минимальные зависимости (bubbletea, lipgloss, go-openai, testify); git — только через CLI, без библиотек | ✅ |
| NFR-02 | Слоистая архитектура: `domain` не зависит от инфраструктуры; UI зависит от интерфейсов (`LLMProvider`, `GitProvider`), а не реализаций | ✅ |
| NFR-03 | Тестируемость: моки через интерфейсы (`mockLLMClient`), HTTP-моки через `httptest`, файловые/git-тесты через `t.TempDir()` | ✅ |
| NFR-04 | Интеграционные тесты LLM пропускаются без `OPENAI_API_KEY`; git-тесты — без установленного git (`t.Skip`) | ✅ |
| NFR-05 | Комментарии в коде и документации — на русском языке | ✅ |
| NFR-06 | Корректная работа с UTF-8 (обработка рун при backspace) | ✅ |

---

## 4. Архитектура

```
cmd/
├── workplace/main.go        — точка входа TUI (флаг -config, загрузка конфига LLM)
└── llmdemo/main.go          — CLI-демо LLM-клиента (потоковый вывод)

internal/
├── domain/                  — доменный слой (без зависимостей от инфраструктуры)
│   ├── artifact.go          — Artifact, ArtifactType, Status, валидация
│   └── stage.go             — Stage, AllStages, ParseStage, StageForType
├── ui/                      — presentation-слой (bubbletea)
│   ├── app.go               — корневая модель, маршрутизация сообщений (включая чанки LLM)
│   ├── sidebar.go           — сайдбар этапов
│   └── chat.go              — чат-панель + интеграция LLM (стриминг через tea.Cmd)
└── infrastructure/
    ├── llm/                 — LLM-клиент
    │   ├── provider.go      — интерфейс LLMProvider + типы
    │   ├── client.go        — реализация поверх go-openai, классификация ошибок
    │   └── config.go        — Config: JSON + env + дефолты
    ├── storage/             — хранилище артефактов
    │   ├── store.go         — интерфейс ArtifactStore + ErrNotFound
    │   ├── markdown.go      — сериализация/парсинг Markdown + YAML front-matter
    │   └── file_store.go    — файловая реализация (.workplace/<id>.md)
    └── git/                 — менеджер репозитория
        ├── provider.go      — интерфейс GitProvider + PullRequest
        └── manager.go       — реализация через os/exec, классификация ошибок, логирование
```

### Ключевые точки интеграции

- **UI → LLM:** `ChatModel.SendMessage` возвращает `tea.Cmd`, который открывает стрим и доставляет по одному `llmChunkMsg` на фрагмент; `App.Update` маршрутизирует чанки в чат независимо от фокуса.
- **Storage → Domain:** `FileStore.ListByStage` фильтрует артефакты через `domain.StageForType`; этап из сайдбара — естественный ключ выборки.
- **Git → Storage:** `.workplace/` лежит внутри репозитория, поэтому каждый коммит артефакта (`Commit("Add epic", [".workplace/epic_001.md"])`) версионирует знание проекта; ветка может соответствовать этапу (например, `epic/auth`).

---

## 5. Конфигурация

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

### Git Manager

| Параметр | Значение |
|---|---|
| Путь к репозиторию | передаётся в `NewGitManager(path)` |
| Автор коммитов (если не задан) | `workplace <workplace@localhost>` — локально в репозитории |
| Зависимость для PR | GitHub CLI (`gh`), авторизованный через `gh auth login` |

---

## 6. Тесты и критерии приёмки

### Запуск

```bash
go test ./...                                  # все тесты (без реального API)
OPENAI_API_KEY=sk-... go test -v ./internal/infrastructure/llm/   # + интеграционные LLM
go test -v ./internal/infrastructure/git/      # git-тесты (нужен git в PATH, иначе skip)
```

### Покрытие тестами

| Пакет | Тесты | Что проверяют |
|---|---|---|
| `internal/ui` | 7 | инициализация App, навигация по этапам, отправка сообщений, стриминг на моке, ошибки LLM в чате, пустое сообщение, история сессии |
| `internal/infrastructure/llm` | 8 | Chat/Stream на httptest-моках (JSON + SSE), таймаут → `ErrTimeout`, 401 → код API, конфиг: дефолты/файл/env/битый JSON; 2 интеграционных (со skip) |
| `internal/infrastructure/storage` | 9 | Save/Load, формат файла с front-matter, парсинг YAML (кавычки, метадата, ошибки), UpdateStatus (+невалидный), ListByStage (+пустое хранилище), ErrNotFound, валидация |
| `internal/infrastructure/git` | 9 | init (+идемпотентность), ветки и коммиты с проверкой через `git log`, переключение веток, несуществующая ветка → ошибка, nothing-to-commit → `ErrNothingToCommit`, пустое сообщение, git not found → `ErrGitNotFound`, логирование команд, парсинг URL PR |
| `internal/domain` | — | покрывается косвенно через storage/ui-тесты |

### Критерии успеха (сводно)

- [x] TUI компилируется и запускается; сайдбар + чат видны
- [x] `Tab` переключает панели, стрелки выбирают этапы, `Esc` завершает
- [x] Сообщение в чате уходит в LLM, ответ стримится по фрагментам
- [x] Ошибки (неверный ключ, таймаут, сеть) показываются в чате
- [x] Клиент работает с OpenAI и локальными LM Studio / Ollama
- [x] Артефакты сохраняются/загружаются как Markdown + YAML front-matter
- [x] Статусы артефактов обновляются, список по этапу получается
- [x] `git init` работает; `.git` создаётся в целевой директории
- [x] Создание и переключение веток работают
- [x] Коммиты работают (проверка через `git log`)
- [x] Ошибки git классифицируются (not found, conflicts, nothing to commit)

---

## 7. Дорожная карта (⏳ запланировано)

| ID | Требование | Приоритет |
|---|---|---|
| ROAD-01 | Интеграция Artifact Store с TUI: создание/редактирование артефактов этапа из чата | высокий |
| ROAD-02 | Отображение списка артефактов этапа в сайдбаре (вложенный список под этапом) | высокий |
| ROAD-03 | Интеграция Git Manager с TUI: ветка на этап, коммит и PR артефактов из чата | высокий |
| ROAD-04 | Системные промпты на каждый этап (роль LLM: «архитектор», «аналитик» и т.д.) | средний |
| ROAD-05 | Отмена стриминга (`Ctrl+C` в чате) через context cancellation | средний |
| ROAD-06 | Непоточный режим Chat как альтернатива Stream (флаг/настройка) | низкий |
| ROAD-07 | Связи между артефактами (story → feature → epic) через Metadata | низкий |
| ROAD-08 | CI: `go build` + `go test` + `golangci-lint` на каждый пуш | средний |

---

## 8. История версий

| День | Что сделано |
|---|---|
| **1** | Каркас TUI: bubbletea, сайдбар этапов, чат-панель, тёмная тема, навигация |
| **2** | LLM-клиент: `LLMProvider`, реализация на go-openai, Chat + Stream, конфиг JSON/env, обработка ошибок |
| **3** | Интеграция LLM в TUI: отправка сообщений, стриминг, индикатор загрузки, ошибки в чате, история сессии |
| **4** | Domain-модели (Artifact, Stage) и Artifact Store (Markdown + YAML front-matter, `.workplace/`) |
| **5** | Git Manager: `GitProvider`, реализация через git CLI, ветки/коммиты/PR, классификация ошибок, логирование команд |