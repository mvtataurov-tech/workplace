# workplace

TUI-приложение на [Bubble Tea](https://github.com/charmbracelet/bubbletea) — рабочее место с навигацией по этапам жизненного цикла разработки, чат-панелью с LLM, хранилищем артефактов проекта и git-менеджером.

> 📋 **Полный перечень требований:** [doc/requirements.md](doc/requirements.md)

## Возможности

- **Сайдбар** со списком этапов: Epic, Requirements, Architecture, Features, Stories, Implementation, Build
- **Чат-панель** с полем ввода, историей сообщений и стриминговым ответом LLM
- Тёмная тема (тёмно-серый фон `#2b2b2b`, белый текст)
- **LLM-клиент** через OpenAI-совместимый API: Chat + Stream, поддержка LM Studio и Ollama
- **Domain-модели и Artifact Store**: артефакты (эпики, требования, архитектура, функции, истории) хранятся как Markdown с YAML front-matter в папке `.workplace/`
- **Git Manager**: инициализация репозитория, ветки, коммиты, pull request'ы — через git CLI

## Управление

| Клавиша | Действие |
|---|---|
| `Tab` | Переключение фокуса между сайдбаром и чатом |
| `↑` / `↓` (или `k` / `j`) | Выбор этапа в сайдбаре |
| `Enter` | Отправка сообщения в чате |
| `Backspace` | Удаление символа во вводе |
| `Esc` / `q` / `Ctrl+C` | Выход из приложения |

## Структура проекта

```
cmd/workplace/main.go              — точка входа TUI
cmd/llmdemo/main.go                — демо LLM-клиента (потоковый вывод)
doc/requirements.md                — документ требований к проекту
internal/ui/app.go                 — корневой компонент (модель bubbletea)
internal/ui/sidebar.go             — левый сайдбар со списком этапов
internal/ui/chat.go                — правая панель для чата + интеграция LLM
internal/domain/artifact.go        — сущность Artifact, типы и статусы
internal/domain/stage.go           — этапы жизненного цикла
internal/infrastructure/llm/       — LLM-клиент (provider/client/config)
internal/infrastructure/storage/   — Artifact Store (store/markdown/file_store)
internal/infrastructure/git/       — Git Manager (provider/manager)
configs/llm-studio.example.json    — пример конфига для LM Studio
```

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

Известные поля (`id`, `type`, `status`, `title`) заполняют структуру, остальные попадают в `Metadata`.

### ArtifactStore

```go
type ArtifactStore interface {
	Save(artifact *domain.Artifact) error
	Load(id string) (*domain.Artifact, error)
	UpdateStatus(id string, status domain.Status) error
	ListByStage(stage domain.Stage) ([]*domain.Artifact, error)
}
```

### Пример использования

```go
store := storage.NewFileStore(".workplace")

// Сохранить эпик
err := store.Save(&domain.Artifact{
	ID: "epic_001", Type: domain.Epic,
	Title: "Система авторизации", Content: "# Эпик\n...",
	Status: domain.Draft,
})

// Загрузить и отправить на ревью
a, _ := store.Load("epic_001")
store.UpdateStatus(a.ID, domain.Review)

// Список артефактов этапа
reqs, _ := store.ListByStage(domain.StageRequirements)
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

## Тесты

```bash
go test ./...
```

Интеграционные тесты LLM-клиента (`TestLLMClientChat`, `TestLLMClientStream`) требуют `OPENAI_API_KEY` и пропускаются без него; git-тесты пропускаются без установленного git; остальные (UI, storage, конфиг) работают на моках и `httptest`.