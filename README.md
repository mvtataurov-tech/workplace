# workplace

TUI-приложение на [Bubble Tea](https://github.com/charmbracelet/bubbletea) — рабочее место с навигацией по этапам жизненного цикла разработки, чат-панелью с LLM, хранилищем артефактов, git-менеджером, генерацией кода по историям, shell runner для сборки, **генерацией CI/CD workflow** и **AI-агентом** с инструментами.

> 📋 **Полный перечень требований:** [doc/requirements.md](doc/requirements.md) · [doc/shell-runner.md](doc/shell-runner.md) · [doc/cicd.md](doc/cicd.md) · [doc/task-tracker.md](doc/task-tracker.md) · [doc/ui.md](doc/ui.md) · [doc/agent.md](doc/agent.md)

## Возможности

- **Сайдбар** со списком этапов: Epic → Requirements → Architecture → Features → Stories → Implementation → Build — с иконками статусов (○ draft, ◑ review, ✓ approved)
- **Чат-панель** с полем ввода, историей сообщений и стриминговым ответом LLM
- Тёмная тема (`#2b2b2b` / белый текст)
- **Любая раскладка ввода**: длина символа проверяется в рунах (UTF-8), поэтому русские команды («утверждаю», «собрать», «справка») и обычный ввод работают из коробки
- **LLM-клиент**: OpenAI-совместимый API (OpenAI, LM Studio, Ollama), Chat + Stream, рассуждения моделей (`reasoning_content`, `</think>...`), список моделей; см. [doc/lm-studio.md](doc/lm-studio.md)
- **Artifact Store**: артефакты как Markdown + YAML front-matter в `.workplace/`
- **Git Manager**: ветки, коммиты, PR — через git CLI
- **Stage Manager**: Draft → Review → Approved; команда «утверждаю» в чате
- **Context Builder + Code Generator**: контекст из артефактов с лимитом токенов; генерация кода по истории (LLM → code blocks → файлы → git-коммит)
- **Shell Runner**: команды сборки и деплоя (`b` в TUI) со стримингом stdout/stderr в code_view панель, таймаутами и отменой через context
- **Таск-трекер**: сворачиваемое дерево Epic → Feature → Story в сайдбаре, цветные статусы, feature-ветка для каждой истории, синхронизация статусов с PR (`t` в сайдбаре; `feature` / `story` / `status` / `sync` в чате); запросы состояний PR при синхронизации выполняются параллельно (до 8 одновременно)
- **CI/CD генерация**: команда `ci` — диалог шагов → `.github/workflows/ci.yml` + git-коммит; справка `help`
- **AI-агент**: ReAct-цикл с инструментами (файлы, git, shell, память), подтверждением рискованных операций и историей сессий — команда `agent <задача>` в чате; см. [doc/agent.md](doc/agent.md)

## Управление

| Клавиша / команда | Действие |
|---|---|
| `Tab` | Переключение фокуса между сайдбаром и правой панелью |
| `↑` / `↓` (или `k` / `j`) | Выбор этапа в сайдбаре |
| `Enter` | Отправка сообщения в чате |
| `утверждаю` + `Enter` | Утверждение текущего этапа (git-коммит «Approve \\<stage\\>») |
| `t` | Фокус на дереве задач: `↑↓` выбор, `←→` свернуть/развернуть, `Enter` детали, `r` синхронизация с Git, `Esc` назад |
| `story <id> <feature_id> <название>` | Новая история + ветка `feature/<id>` (также `feature …`, `status …`, `sync`) |
| `b` | Запуск сборки (`WORKPLACE_BUILD_CMD`, иначе `go build ./...`) |
| `build <cmd>` / `:build <cmd>` / `собрать <cmd>` + `Enter` | Сборка своей командой из чата |
| `ci` + `Enter` | Диалог генерации GitHub Actions workflow (шаги через `;`) |
| `ci <шаги>` + `Enter` | Немедленная генерация ci.yml, например `ci Build: go build ./... ; Test: go test ./...` |
| `agent <задача>` + `Enter` | Запуск AI-агента с задачей (также `/agent`, `agent history`, `agent resume <id>`) |
| `c` | Закрыть панель сборки / агента (вернуться в чат) |
| `?` | Модальная справка: горячие клавиши, описание этапа, команды чата |
| `h` / `help` / `справка` | Справка по управлению в чате |
| `Ctrl+S` | Сохранить последний ответ AI как артефакт текущего этапа |
| `Ctrl+Enter` | Утвердить текущий этап (в терминалах приходит как `Ctrl+J`) |
| `Ctrl+B` | Открыть / закрыть таск-трекер |
| `Ctrl+L` | Очистить чат |
| `Ctrl+R` | Перезапустить сборку |
| `Ctrl+T` | Переключить тему (dark / light / high-contrast) |
| `/approve`, `/build [cmd]`, `/deploy [cmd]`, `/theme [имя]`, `/clear`, `/help` | Команды чата со слэшем |
| `Esc` во время сборки / диалога CI | Отмена команды / отмена диалога |
| `Esc` / `q` | Выход из приложения |
| `Ctrl+C` | Во время ответа LLM или работы агента — отмена стриминга/агента; иначе выход |

Темы и клавиши настраиваются в `.workplace/config.yaml` (пример: [configs/config.example.yaml](configs/config.example.yaml), подробности: [doc/ui.md](doc/ui.md)):

```yaml
theme: dark            # dark | light | high-contrast
keybindings:
  save: ctrl+s
  approve: ctrl+enter
  task_tracker: ctrl+b
```

В нижней строке — статус-бар: ветка Git, модель LLM, тема и индикатор несохранённых изменений.

> 💡 Chat-команды можно набирать на любой раскладке — ввод проверяется по рунам UTF-8, а не байтам.

## Структура проекта

```
cmd/workplace/main.go              — точка входа TUI
cmd/llmdemo/main.go                — демо LLM-клиента (потоковый вывод)
doc/requirements.md                — документ требований к проекту
doc/shell-runner.md                — требования Shell Runner (SR-01…SR-14)
doc/cicd.md                        — CI/CD генерация и полировка (CD-01…CD-12)
doc/agent.md                       — AI-агент: архитектура, инструменты, безопасность
doc/agent-tools.md                 — детали каждого инструмента агента
doc/agent-security.md              — политика безопасности агента
doc/agent-memory.md                — система памяти агента
doc/agent-ui.md                    — интеграция агента с TUI и веб
scripts/run.sh, scripts/test.sh    — скрипты локального запуска и тестов
scripts/check_coverage.sh          — пороги покрытия по модулям (make test-cover-modules)
Makefile, .github/workflows/test.yml — make test*, CI: gofmt + vet + race + покрытие
doc/testing.md                     — тесты: моки, фикстуры, покрытие, CI
doc/mcp.md                         — MCP: Jira, Confluence, MCP-шлюз
internal/ui/                       — TUI: app / sidebar / chat / build / help / styles (темы) / keymap / config / statusbar
internal/domain/                   — Artifact, Stage, статусы
internal/app/stage_manager.go      — переходы и утверждение этапов (rollback + TOCTOU-проверка)
internal/app/context_builder.go    — сборка промпта из артефактов + лимит токенов
internal/app/code_generator.go     — генерация кода: LLM → файлы → git-коммит
internal/app/task_service.go       — таск-трекер: дерево, ветки историй, синхронизация с PR
internal/ui/task_tracker.go        — дерево задач в сайдбаре
internal/app/ci_generator.go       — генерация GitHub Actions workflow + коммит
internal/app/agent/                — ядро AI-агента (ReAct-цикл, инструменты, память, безопасность)
internal/app/agent/tools/          — инструменты агента (файлы, git, shell, MCP, память)
internal/ui/agent_*.go             — панель и раннер агента в TUI
internal/web/agent_*.go            — REST + SSE сервис агента в вебе
examples/agent/                    — примеры программного использования агента
internal/infrastructure/llm/       — LLM-клиент (provider/client/config)
internal/infrastructure/shell/     — Shell Runner (provider/runner): Run + Stream
internal/infrastructure/storage/   — Artifact Store (store/markdown/file_store)
internal/infrastructure/git/       — Git Manager (provider/manager)
configs/llm-studio.example.json    — пример конфига для LM Studio
configs/workplace.example.env      — пример переменных окружения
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

Скрипты сами выполняют `go mod tidy` при первом запуске и проверяют компиляцию. Примеры переменных окружения — [configs/workplace.example.env](configs/workplace.example.env).

## CI/CD генерация

Команда **`ci`** в чате открывает диалог: пользователь вводит шаги (через `;`, формат `[имя:] команда`) или принимает стандартный Go CI пустым вводом. Генерируется `.github/workflows/ci.yml` и делается git-коммит.

```text
Вы:  ci
AI:  CI/CD: введите шаги через «;» … Пустой ввод — стандартный Go CI. Esc — отмена.
Вы:  Lint: golangci-lint run ; Test: go test ./...
AI:  ✓ CI сгенерирован: .github/workflows/ci.yml (2 шагов) + git-коммит
```

```go
generator := app.NewCICDGenerator(gitManager)
path, err := generator.Generate(app.DefaultCIConfig(), true)
// → .github/workflows/ci.yml + коммит «ci: add GitHub Actions workflow»
```

Результат (дефолтная конфигурация):

```yaml
name: CI
on:
  - push
jobs:
  build:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - name: Setup Go
        uses: actions/setup-go@v5
        with:
          go-version: '1.21'
      - name: Build
        run: go build ./...
      - name: Test
        run: go test ./...
```

Подробности: [doc/cicd.md](doc/cicd.md).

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

**Умная обрезка (`ContextOptions`):**

```go
builder := app.NewContextBuilder(fileStore, app.RuneTokenizer{}) // токенизатор опционален
messages, err := builder.BuildForStory("story_001", app.ContextOptions{
    MaxTokens: 4000,
    Priority:  []app.ContextPriority{app.Story, app.Architecture, app.Requirements, app.Code},
})
if errors.Is(err, app.ErrStoryTooLarge) { /* история сама не помещается в лимит */ }

builder.LastReport()                         // режим каждой секции и файла: full/summary/truncated/partial/omitted
builder.GetRelevantFiles(story, fileList)    // файлы, упомянутые в истории
builder.CacheStats(); builder.InvalidateCache("") // кэш числа токенов файлов
```

Алгоритм предсказуем: бюджет раздаётся сверху вниз по приоритету. История никогда не обрезается (если она с системным промптом больше лимита — `ErrStoryTooLarge`). Архитектура и требования включаются целиком, иначе заменяются кратким содержанием (заголовки + первый абзац), иначе жёстко обрезаются. Файлы кода: сначала упомянутые в истории (в порядке упоминания), затем остальные по алфавиту; файл включается целиком, при нехватке места — частично (если осталось ≥ 32 токенов), иначе пропускается. Итог перепроверяется токенизатором и при превышении бюджет уменьшается, поэтому лимит не превышается. Число токенов файлов кэшируется по (mtime, размер) и сбрасывается при изменении файла. По умолчанию 1 руна ≈ 1 токен.

Усечение секций (`truncateParts`) — **O(N)**: длины секций вычисляются одним проходом при входе и поддерживаются инкрементально при усечении (без пересчёта суммы всех частей на каждой итерации), а выбор секции с наименьшим приоритетом кэшируется между итерациями. Эквивалентность наивной реализации закреплена тестом `TestTruncatePartsEquivalenceWithReference`, линейность — бенчмарком `BenchmarkTruncateParts`.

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

Блок без директивы `// filename:` сохраняется как `generated_N` с расширением языка.

#### Языки программирования

Поддерживаются Go, Python, JavaScript, TypeScript, Java и Rust. Язык, фреймворк и
тестовый фреймворк задаются в `.workplace/config.yaml` (остальные ключи файла — `theme`,
`keybindings` — не затрагиваются):

```yaml
language: python        # go | python | javascript | typescript | java | rust (алиасы: js, ts, py)
framework: django
test_framework: pytest
validate: true          # false — не запускать линтеры после генерации
```

Если `language` не указан, он определяется по файлам проекта: `go.mod` → Go,
`package.json` → JavaScript (с `tsconfig.json` — TypeScript), `requirements.txt` → Python,
`pom.xml` / `build.gradle` → Java, `Cargo.toml` → Rust; иначе Go.

```go
cfg, err := app.LoadProjectConfig(".workplace/config.yaml", ".") // err — предупреждение, cfg рабочий
generator := app.NewCodeGenerator(llmClient, fileStore, gitManager, cfg)
```

Промпт зависит от языка (`llm.CodePrompt`: практики, стиль, пример кода). После записи файлов
запускаются форматтеры и линтеры: Go — `gofmt`, `go vet`; Python — `black`, `flake8`;
JavaScript/TypeScript — `prettier`, `eslint`; Rust — `rustfmt`, `cargo clippy`. Недоступный
инструмент пропускается, замечания не прерывают генерацию — итог в `generator.LastReport()`.

## Stage Manager

Управление жизненным циклом этапов: **Draft → Review → Approved**. Переход на следующий этап возможен только с утверждённого; этап нельзя пропустить. При утверждении текущего этапа: артефакты помечаются approved, делается git-коммит **«Approve \\<stage\\>»**, текущий этап переключается на следующий.

```go
manager := app.NewStageManager(fileStore, gitManager)

manager.CanTransition(domain.Epic, domain.Requirements) // false, пока Epic не approved
manager.Transition(domain.StageEpic, domain.Approved)   // утверждение + коммит + переход
manager.GetCurrentStage()                               // requirements
manager.Statuses()                                      // статусы для сайдбара
```

### Надёжность утверждения (state management)

- **Откат артефактов (rollback).** `ArtifactStore` не поддерживает транзакции — утверждение этапа это последовательность независимых `UpdateStatus`. Если `UpdateStatus` падает на середине списка или git-коммит не удался, артефакты, уже переведённые в approved, возвращаются к своим прежним статусам (best-effort откат), а ошибки самого отката добавляются к основной ошибке через `errors.Join` — несогласованность состояния видна вызывающей стороне. Окно уязвимости минимизировано: все записи выполняются под блокировкой менеджера, а откат запускается при первой же ошибке, до дальнейших побочных эффектов (коммита и продвижения этапа). Статус этапа в памяти тоже откатывается — этап не остаётся «утверждённым» без коммита.
- **TOCTOU-проверка валидации.** ИИ-валидация (`SetStageValidator`) выполняется до захвата мьютекса (запрос к LLM долгий), поэтому между валидацией и коммитом артефакты могли измениться (TUI, веб или внешний процесс напрямую через хранилище). На момент валидации запоминается fingerprint состояния артефактов (детерминированный хэш ID + статусов + содержимого); `Transition` перечитывает состояние этапа под блокировкой непосредственно перед утверждением и сверяет его. Fingerprint не совпал — утверждение блокируется с ошибкой «состояние этапа изменилось с момента валидации» до повторной валидации (`/validate`). Без валидатора проверка не выполняется (обратная совместимость).

Тесты отката и TOCTOU-проверки: `internal/app/stage_manager_consistency_test.go`.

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

`ListByStage` фильтрует файлы по этапу **по голове файла**: читаются только первые байты (front-matter, до 8 KiB) и извлекается поле `type` — тела артефактов чужих этапов не читаются и не парсятся целиком. Для битого или необычного front-matter (не закрыт, строка без `key: value`, нет поля `type`) выполняется fallback на полный `Load` — поведение для повреждённых файлов сохранено.

## LLM-клиент (кратко)

```go
type LLMProvider interface {
	Chat(ctx context.Context, messages []Message, opts ChatOptions) (*Response, error)
	Stream(ctx context.Context, messages []Message, opts ChatOptions) (<-chan StreamChunk, error)
}
```

Конфигурация (приоритет: **env > JSON-файл > дефолты**): `WORKPLACE_LLM_ENDPOINT`, `WORKPLACE_LLM_API_KEY`, `WORKPLACE_LLM_MODEL`, `WORKPLACE_LLM_MAX_TOKENS` или `-config configs/llm-studio.example.json`. Ошибки: `llm.ErrTimeout`, `llm.ErrNetwork`, коды API.

## Кэш и повторы запросов LLM

Ответы LLM кэшируются в `.workplace/cache/llm/{hash}.json` (ключ — хэш промпта и параметров), ошибки сети, 429 и 5xx повторяются с экспоненциальной задержкой, а при недоступности основной модели используется запасная. Настройки — в `.workplace/config.yaml`:

```yaml
cache:
  enabled: true
  ttl: 24h
  max_size: 100MB
llm:
  model: gpt-4
  fallback_model: gpt-3.5-turbo
  retry: {max_attempts: 3, initial_delay: 1s, max_delay: 8s}
```

Команды чата: `/cache-stats` (попадания, промахи, сэкономленные токены), `/clear-cache`. Журнал ошибок — `.workplace/logs/llm.log` (кэш и журнал не попадают в git: `.gitignore`). Ответы запасной модели и оборванные ответы не кэшируются. Подробности — в [doc/cache-retry.md](doc/cache-retry.md).

## AI-агент

Агент с ReAct-циклом (reason → act → observe) поверх Function Calling: читает и пишет файлы, выполняет shell-команды, коммитит в git, помнит знания между сессиями и запрашивает подтверждение рискованных операций. Требует LLM с поддержкой **function calling**; агент opt-in.

**Команды чата:**

```text
agent Создай функцию сортировки массива
agent Исправь баг в internal/app/stage_manager.go
agent Напиши тесты для CodeGenerator
agent Рефактори ContextBuilder, вынеси токенизатор
agent history            # последние 10 сессий
agent resume <id>        # повторить задачу сохранённой сессии
```

**Программный запуск:**

```go
client := llm.NewLLMClient(cfg)
reg := agent.NewToolRegistry()
tools.RegisterAll(reg, tools.NewFileWriteTool("."), tools.NewThinkTool())

a := agent.NewAgent(agent.AgentConfig{Model: "qwen2.5-coder"}, agent.AgentDeps{
    LLM: client, Registry: reg, WorkDir: ".",
})
res, err := a.Run(ctx, "Создай файл hello.txt")
// res.FinalAnswer, res.FilesChanged, res.Steps, res.TotalTokens
```

- **Инструменты**: file_read/file_write, git_status/diff/log/commit, shell_exec, think, context_get, artifact_*, task_*, memory_*, mcp_call + встроенный attempt_completion — [doc/agent-tools.md](doc/agent-tools.md)
- **Безопасность**: классификация риска (safe → critical), политика автоподтверждения, whitelist/blacklist команд, аудит-лог, лимиты токенов — [doc/agent-security.md](doc/agent-security.md)
- **Память**: краткосрочная с суммаризацией, долгосрочная (file/vector), автоизвлечение знаний — [doc/agent-memory.md](doc/agent-memory.md)
- **UI**: панель агента в TUI и SSE-стриминг в вебе — [doc/agent-ui.md](doc/agent-ui.md)

Примеры — [`examples/agent/`](examples/agent/) (basic, custom_tool, custom_policy). Конфигурация — секция `agent:` в `.workplace/config.yaml`. Сессии сохраняются в `.workplace/agent-sessions/`. Подробности — [doc/agent.md](doc/agent.md).

## Веб-версия

`./scripts/run-web.sh` → `http://127.0.0.1:8080`: чат со стримингом по SSE, прогресс-бар, отмена, повтор и окно «Настройки». Подробности и API — в [doc/web.md](doc/web.md).

## Стриминг ответов

Подробности — в [doc/streaming.md](doc/streaming.md): прогресс-бар (токены, ток/сек, оценка времени), статусы, отмена `Ctrl+C`, повтор `/retry`.

## Тесты

```bash
./scripts/test.sh          # или go test ./...
make test-race             # с детектором гонок
make test-cover            # coverage.out + coverage.html
make test-cover-modules    # пороги: core-модули 80%, file_store 90%, всего 80%
make test-integration      # интеграционные (настоящие git/shell, LLM — httptest)
make test-e2e              # E2E AI-агента в реальном TUI (тег e2e, POSIX)
make bench-agent           # бенчмарки ReAct-цикла и инструментов агента
make test-ci               # gofmt + vet + race + покрытие + пороги (как в CI)
```

Моки (`internal/app/mocks`, testify), фабрики артефактов (`internal/testutil`) и фикстуры (`internal/testdata`) описаны в [doc/testing.md](doc/testing.md). Интеграционные тесты (настоящие git и shell, LLM через `httptest`): `make test-integration`; семь сценариев ReAct-цикла агента — `tests/integration/agent_test.go`.

Интеграционные тесты LLM требуют `OPENAI_API_KEY` (иначе skip); git-тесты — установленного git; shell-тесты используют `/bin/sh`; остальные работают на моках и `httptest`. Сквозной сценарий `TestFullWorkflow` покрывает весь путь: этапы → код → сборка → CI. Покрытие `internal/...` — около 87%; Stage Manager, Context Builder и Code Generator — выше 95%, file_store — выше 95%.
