# workplace

TUI-приложение на [Bubble Tea](https://github.com/charmbracelet/bubbletea) — рабочее место с навигацией по этапам жизненного цикла разработки, чат-панелью с LLM, хранилищем артефактов, git-менеджером, генерацией кода по историям и shell runner для сборки/деплоя.

> 📋 **Полный перечень требований:** [doc/requirements.md](doc/requirements.md) · [doc/shell-runner.md](doc/shell-runner.md)

## Возможности

- **Сайдбар** со списком этапов: Epic → Requirements → Architecture → Features → Stories → Implementation → Build — с иконками статусов (○ draft, ◑ review, ✓ approved)
- **Чат-панель** с полем ввода, историей сообщений и стриминговым ответом LLM
- Тёмная тема (`#2b2b2b` / белый текст)
- **LLM-клиент**: OpenAI-совместимый API (OpenAI, LM Studio, Ollama), Chat + Stream
- **Artifact Store**: артефакты как Markdown + YAML front-matter в `.workplace/`
- **Git Manager**: ветки, коммиты, PR — через git CLI
- **Stage Manager**: Draft → Review → Approved; команда «утверждаю» в чате
- **Context Builder + Code Generator**: контекст из артефактов с лимитом токенов; генерация кода по истории (LLM → code blocks → файлы → git-коммит)
- **Shell Runner**: команды сборки и деплоя (`b` в TUI) со стримингом stdout/stderr в code_view панель, таймаутами и отменой через context

## Управление

| Клавиша / команда | Действие |
|---|---|
| `Tab` | Переключение фокуса между сайдбаром и правой панелью |
| `↑` / `↓` (или `k` / `j`) | Выбор этапа в сайдбаре |
| `Enter` | Отправка сообщения в чате |
| `утверждаю` + `Enter` | Утверждение текущего этапа (git-коммит «Approve \\<stage\\>») |
| `b` | Запуск сборки (`WORKPLACE_BUILD_CMD`, иначе `go build ./...`) |
| `build <cmd>` / `:build <cmd>` / `собрать <cmd>` + `Enter` | Сборка своей командой из чата |
| `c` | Закрыть панель сборки (вернуться в чат) |
| `Esc` во время сборки | Отмена выполняющейся команды |
| `Esc` / `q` / `Ctrl+C` | Выход из приложения |

## Структура проекта

```
cmd/workplace/main.go              — точка входа TUI
cmd/llmdemo/main.go                — демо LLM-клиента (потоковый вывод)
doc/requirements.md                — документ требований к проекту
doc/shell-runner.md                — требования Shell Runner (SR-01…SR-14)
scripts/run.sh, scripts/test.sh    — скрипты локального запуска и тестов
internal/ui/                       — TUI: app / sidebar / chat / build (+ интеграция LLM)
internal/domain/                   — Artifact, Stage, статусы
internal/app/stage_manager.go      — переходы и утверждение этапов
internal/app/context_builder.go    — сборка промпта из артефактов + лимит токенов
internal/app/code_generator.go     — генерация кода: LLM → файлы → git-коммит
internal/infrastructure/llm/       — LLM-клиент (provider/client/config)
internal/infrastructure/shell/     — Shell Runner (provider/runner): Run + Stream
internal/infrastructure/storage/   — Artifact Store (store/markdown/file_store)
internal/infrastructure/git/       — Git Manager (provider/manager)
configs/llm-studio.example.json    — пример конфига для LM Studio
```

## Быстрый старт

```bash
chmod +x scripts/*.sh        # один раз (или запускать через bash)

# Запуск TUI
WORKPLACE_LLM_API_KEY=sk-... ./scripts/run.sh                    # OpenAI
./scripts/run.sh -config configs/llm-studio.example.json         # LM Studio / Ollama

# Тесты
./scripts/test.sh
```

Скрипты сами выполняют `go mod tidy` при первом запуске и проверяют компиляцию.

## Shell Runner

Выполнение команд сборки и деплоя: блокирующий режим или построчный стриминг stdout/stderr. Таймауты и отмена — через context; ошибки типизированы (`CommandNotFoundError`, `ExitError`, `TimeoutError`).

```go
runner := shell.NewShellRunner(shell.WithTimeout(2 * time.Minute))

// Блокирующий режим.
result, err := runner.Run(ctx, "npm run build", "/path/to/project")
if shell.IsExitError(err) {
    log.Printf("build failed: exit %d", result.ExitCode)
}

// Стриминг (построчно).
stdout, stderr, err := runner.Stream(ctx, "npm run build", "/path/to/project")
for line := range stdout {
    fmt.Println(line)
}
```

**В TUI:** клавиша `b` запускает сборку (`WORKPLACE_BUILD_CMD`, иначе `go build ./...`), из чата — `build <cmd>` / `собрать <cmd>`. Вывод стримится в code_view панель (stderr — красным), `Esc` отменяет выполнение, `c` возвращает в чат. Подробности: [doc/shell-runner.md](doc/shell-runner.md).

## Context Builder и Code Generator

### Context Builder

Собирает промпт для LLM из артефактов проекта:

```go
builder := app.NewContextBuilder(fileStore)
builder.SetMaxTokens(8000)   // лимит токенов (дефолт)
builder.SetSourceDir(".")    // исходный код в контексте (опционально)

// Контекст для этапа: системный промпт + артефакты этапа.
messages, err := builder.BuildForStage(domain.StageRequirements)

// Контекст для истории: Story + Architecture + Requirements + Source.
messages, err := builder.BuildForStory("story_001")
```

**Лимит токенов:** если контекст превышает `maxTokens`, секции обрезаются по приоритету **Story > Architecture > Requirements > Source** (оценка — консервативная эвристика: 1 руна ≈ 1 токен).

### Code Generator

Полный цикл генерации кода по истории:

```go
generator := app.NewCodeGenerator(llmClient, fileStore, gitManager)
generator.SetOutputDir(".")   // куда писать файлы (дефолт)

err := generator.GenerateCode("story_001")
// 1. Контекст из артефактов (ContextBuilder)
// 2. Запрос к LLM с инструкцией «верни код в ```go блоках»
// 3. Парсинг code blocks; имя файла из «// filename: X.go»
// 4. Запись файлов в проект (с защитой от path traversal)
// 5. Git-коммит «feat(story_001): generated code»
```

Формат ответа LLM:

````markdown
```go
// filename: main.go
package main
...
```
````

Блок без директивы `// filename:` сохраняется как `generated_N.go`.

## Stage Manager

Управление жизненным циклом этапов: **Draft → Review → Approved**. Переход на следующий этап возможен только с утверждённого; этап нельзя пропустить. При утверждении текущего этапа: артефакты помечаются approved, делается git-коммит **«Approve \\<stage\\>»**, текущий этап переключается на следующий.

```go
manager := app.NewStageManager(fileStore, gitManager)

manager.CanTransition(domain.Epic, domain.Requirements) // false, пока Epic не approved
manager.Transition(domain.StageEpic, domain.Approved)   // утверждение + коммит + переход
manager.GetCurrentStage()                               // requirements
manager.Statuses()                                      // статусы для сайдбара
```

## Artifact Store и Git Manager (кратко)

```go
// Хранилище артефактов: .workplace/<id>.md (Markdown + YAML front-matter).
store := storage.NewFileStore(".workplace")
store.Save(&domain.Artifact{ID: "epic_001", Type: domain.Epic, ...})
store.UpdateStatus("epic_001", domain.Review)
reqs, _ := store.ListByStage(domain.StageRequirements)

// Git-менеджер через CLI.
g := git.NewGitManager(".")
g.Init()
g.CreateBranch("epic/auth")
g.Commit("Add epic", []string{".workplace/epic_001.md"})
pr, _ := g.CreatePullRequest("Эпик: авторизация", "...", "epic/auth", "main") // через gh
```

## LLM-клиент (кратко)

```go
type LLMProvider interface {
	Chat(ctx context.Context, messages []Message, opts ChatOptions) (*Response, error)
	Stream(ctx context.Context, messages []Message, opts ChatOptions) (<-chan StreamChunk, error)
}
```

Конфигурация (приоритет: **env > JSON-файл > дефолты**): `WORKPLACE_LLM_ENDPOINT`, `WORKPLACE_LLM_API_KEY`, `WORKPLACE_LLM_MODEL` или `-config configs/llm-studio.example.json`. Ошибки: `llm.ErrTimeout`, `llm.ErrNetwork`, коды API.

## Тесты

```bash
./scripts/test.sh        # или go test ./...
```

Интеграционные тесты LLM требуют `OPENAI_API_KEY` (иначе skip); git-тесты — установленного git; shell-тесты используют `/bin/sh`; остальные работают на моках и `httptest`. Всего ~70 тестов в 6 пакетах.