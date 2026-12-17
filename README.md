# workplace

TUI-приложение на [Bubble Tea](https://github.com/charmbracelet/bubbletea) — рабочее место с навигацией по этапам жизненного цикла разработки, чат-панелью с LLM, хранилищем артефактов, git-менеджером и управлением этапами.

> 📋 **Полный перечень требований:** [doc/requirements.md](doc/requirements.md)

## Возможности

- **Сайдбар** со списком этапов: Epic, Requirements, Architecture, Features, Stories, Implementation, Build — с иконками статусов (○ draft, ◑ review, ✓ approved)
- **Чат-панель** с полем ввода, историей сообщений и стриминговым ответом LLM
- Тёмная тема (тёмно-серый фон `#2b2b2b`, белый текст)
- **LLM-клиент** через OpenAI-совместимый API: Chat + Stream, поддержка LM Studio и Ollama
- **Domain-модели и Artifact Store**: артефакты хранятся как Markdown с YAML front-matter в папке `.workplace/`
- **Git Manager**: ветки, коммиты, pull request'ы — через git CLI
- **Stage Manager**: переходы этапов Draft → Review → Approved; команда «утверждаю» в чате утверждает этап, обновляет артефакты и делает git-коммит

## Управление

| Клавиша / команда | Действие |
|---|---|
| `Tab` | Переключение фокуса между сайдбаром и чатом |
| `↑` / `↓` (или `k` / `j`) | Выбор этапа в сайдбаре |
| `Enter` | Отправка сообщения в чате |
| `утверждаю` + `Enter` | Утверждение текущего этапа (git-коммит «Approve \<stage\>», переход дальше) |
| `Backspace` | Удаление символа во вводе |
| `Esc` / `q` / `Ctrl+C` | Выход из приложения |

## Структура проекта

```
cmd/workplace/main.go              — точка входа TUI
cmd/llmdemo/main.go                — демо LLM-клиента (потоковый вывод)
doc/requirements.md                — документ требований к проекту
internal/ui/app.go                 — корневой компонент + команда «утверждаю»
internal/ui/sidebar.go             — сайдбар этапов со статусами
internal/ui/chat.go                — чат-панель + интеграция LLM
internal/domain/artifact.go        — сущность Artifact, типы и статусы
internal/domain/stage.go           — этапы жизненного цикла
internal/app/stage_manager.go      — Stage Manager: переходы и утверждение этапов
internal/infrastructure/llm/       — LLM-клиент (provider/client/config)
internal/infrastructure/storage/   — Artifact Store (store/markdown/file_store)
internal/infrastructure/git/       — Git Manager (provider/manager)
configs/llm-studio.example.json    — пример конфига для LM Studio
```

## Stage Manager

Управление жизненным циклом этапов: **Draft → Review → Approved**. Переход на следующий этап возможен только с утверждённого; этап нельзя пропустить.

При утверждении текущего этапа:
1. Все его артефакты помечаются `approved` в Artifact Store
2. Делается git-коммит **«Approve \<stage\>»** с файлами `.workplace/<id>.md`
3. Текущий этап переключается на следующий

```go
manager := app.NewStageManager(fileStore, gitManager)

// Проверка перехода (соседний этап + исходный Approved).
manager.CanTransition(domain.Epic, domain.Requirements) // false, пока Epic не approved

// Утверждение этапа из кода или команды «утверждаю» в чате.
err := manager.Transition(domain.StageEpic, domain.Approved)

manager.GetCurrentStage()   // requirements
manager.GetStageStatus(...) // draft / review / approved
manager.Statuses()          // статусы всех этапов — для сайдбара
```

Зависимости — узкие интерфейсы (`artifactStorer`, `gitCommitter`): `storage.FileStore` и `git.GitManager` подключаются структурно, в тестах используются моки.

## Domain-модели и Artifact Store

### Сущности

- **Artifact** — `ID`, `Type` (epic/requirement/architecture/feature/story), `Title`, `Status` (draft/review/approved), `Metadata map[string]string`, `Content` (Markdown)
- **Stage** — 7 этапов: epic → requirements → architecture → features → stories → implementation → build; тип артефакта сопоставляется с этапом через `domain.StageForType`

### Формат хранения

Каждый артефакт — файл `.workplace/<id>.md`:

```markdown
---
id: epic_001
type: epic
status: draft
title: Система авторизации
author: tataurov
---

# Эпик

Описание эпика...
```

### ArtifactStore

```go
type ArtifactStore interface {
	Save(artifact *domain.Artifact) error
	Load(id string) (*domain.Artifact, error)
	UpdateStatus(id string, status domain.Status) error
	ListByStage(stage domain.Stage) ([]*domain.Artifact, error)
}
```

## Git Manager

Интерфейс `GitProvider` — работа с репозиторием через git CLI (`os/exec`):

```go
type GitProvider interface {
	Init() error
	CreateBranch(name string) error
	Checkout(branch string) error
	Commit(message string, files []string) error
	CreatePullRequest(title, body, source, target string) (*PullRequest, error)
	GetCurrentBranch() (string, error)
}
```

### Пример использования

```go
g := git.NewGitManager("/path/to/repo")

_ = g.Init()                              // git init + автор коммитов
_ = g.CreateBranch("epic/auth")           // создание ветки с переключением
_ = g.Commit("Add epic", []string{".workplace/epic_001.md"})
branch, _ := g.GetCurrentBranch()         // epic/auth

// PR через GitHub CLI (gh) — из epic/auth в main
pr, err := g.CreatePullRequest("Эпик: авторизация", "Описание", "epic/auth", "main")
```

Классификация ошибок: `git.ErrGitNotFound`, `git.ErrNothingToCommit`, конфликты слияния, `git.ErrGHNotFound`. Логирование команд — через `g.SetLogger(func(cmd string) { ... })`.

## LLM-клиент

Интерфейс `LLMProvider`:

```go
type LLMProvider interface {
	Chat(ctx context.Context, messages []Message, opts ChatOptions) (*Response, error)
	Stream(ctx context.Context, messages []Message, opts ChatOptions) (<-chan StreamChunk, error)
}
```

### Конфигурация

Приоритет: **переменные окружения > JSON-файл > значения по умолчанию**.

Переменные окружения: `WORKPLACE_LLM_ENDPOINT`, `WORKPLACE_LLM_API_KEY`, `WORKPLACE_LLM_MODEL`.

Пример JSON-конфига для LM Studio (`configs/llm-studio.example.json`):

```json
{
  "endpoint": "http://localhost:1234/v1",
  "apiKey": "lm-studio",
  "model": "local-model",
  "timeoutSeconds": 120
}
```

Для Ollama: `WORKPLACE_LLM_ENDPOINT=http://localhost:11434/v1`.

### Обработка ошибок

- `llm.ErrTimeout` — таймаут запроса (контекст или сеть)
- `llm.ErrNetwork` — сетевая ошибка (соединение, DNS)
- Ошибки API (`invalid_api_key`, лимиты и т.п.) оборачиваются с кодом из ответа

## Запуск TUI

```bash
go mod tidy

# OpenAI (ключ из переменной окружения)
WORKPLACE_LLM_API_KEY=sk-... go run ./cmd/workplace

# LM Studio / Ollama (конфиг из файла)
go run ./cmd/workplace -config configs/llm-studio.example.json
```

> 💡 Запускайте из корня git-репозитория проекта — Stage Manager коммитит артефакты в репозиторий текущей директории.

## Тесты

```bash
go test ./...
```

Интеграционные тесты LLM-клиента требуют `OPENAI_API_KEY` и пропускаются без него; git-тесты пропускаются без установленного git; остальные (UI, app, storage, конфиг) работают на моках и `httptest`.