# Тесты (день 22)

Юнит-тесты core-логики: Stage Manager, Context Builder, Code Generator и Artifact Store (FileStore). Цель — безопасный рефакторинг: любое изменение поведения должно ломать тест.

## Запуск

| Команда | Что делает |
|---|---|
| `make test` | все юнит-тесты `./internal/...` |
| `make test-race` | то же с детектором гонок |
| `make test-cover` | `coverage.out`, `coverage.html`, итоговый процент |
| `make test-cover-modules` | пороги покрытия по файлам (`scripts/check_coverage.sh`) |
| `make test-ci` | gofmt, vet, race, покрытие и пороги, как в CI |

Интеграционные тесты LLM требуют `OPENAI_API_KEY` (иначе пропускаются); git-тесты — установленного git.

## Пороги покрытия

| Модуль | Файл | Порог | Факт на момент PR |
|---|---|---|---|
| Stage Manager | `app/stage_manager.go` | 80% | 100% |
| Context Builder | `app/context_builder.go`, `context_story.go` | 80% | 100% / 96.6% |
| Code Generator | `app/code_generator.go` | 80% | 100% |
| FileStore | `storage/file_store.go` | 90% | 98.1% |
| Парсер front-matter | `storage/markdown.go` | 90% | 100% |
| Всё `internal/...` | — | 80% | 87.4% |

Пороги проверяет `scripts/check_coverage.sh` по профилю `coverage.out`; CI падает, если любой порог не выполнен.

## Инфраструктура

- `internal/app/mocks` — моки на `testify/mock`: `MockLLMProvider`, `MockGitProvider`, `MockArtifactStore`. Проверка реализации интерфейсов `llm.LLMProvider`, `git.GitProvider`, `storage.ArtifactStore` — на этапе компиляции.
- `internal/testutil` — фабрика `NewArtifact(opts...)` с опциями `WithID/WithTitle/WithStatus/WithType/WithContent/WithMetadata`, `LargeContent(sizeKB)`, `Fixture(t, "artifacts/valid_epic.md")`, `CopyProject(t, "projects/go_project")` (копия проекта-фикстуры во временную папку).
- `internal/testdata` — фикстуры:
  - `artifacts/` — валидные эпик, требования, архитектура, история, спецсимволы; битые: нет front-matter, незакрытый front-matter, строка без `key: value`, нет заголовка;
  - `projects/` — мини-проекты Go (`main.go`, `utils.go`, `other.go`), Python и JS;
  - `llm_responses/` — ответы LLM: один файл, несколько файлов, без code block, битый код, с пояснениями, Python.

Файл артефакта размером 1 МБ в репозитории не хранится: тесты создают его через `testutil.LargeContent`.

## Файлы тестов

| Файл | Что проверяет |
|---|---|
| `app/stage_manager_mock_test.go` | таблица `CanTransition`, утверждение этапа (артефакты, git-коммит, продвижение), откат статуса при сбое хранилища и git, невалидные аргументы, параллельные вызовы |
| `app/context_builder_mock_test.go` | контекст каждого этапа, приоритеты обрезки, `ErrStoryTooLarge`, релевантность файлов кода, токенизатор, кэш токенов файлов и его инвалидация |
| `app/code_generator_mock_test.go` | генерация на моках, разбор ответов LLM (20 случаев), ошибки LLM/git/ФС, path traversal, валидатор, настройки |
| `storage/file_store_fixtures_test.go` | Save/Load/UpdateStatus/ListByStage, ошибки файловой системы, front-matter, подмена полей, CRLF, артефакт 1 МБ |

Прежние тесты (`stage_manager_test.go`, `file_store_test.go` и др.) сохранены и работают на лёгких ручных заглушках.

## Принятые в тестах решения

- Моки testify используются там, где важны вызовы и аргументы; запись файлов проверяется на реальной файловой системе в `t.TempDir()` (у CodeGenerator нет абстракции ФС).
- Тесты независимы и помечены `t.Parallel()`; прогон с `-shuffle=on` стабилен.
- Контекстов с отменой в API Stage Manager нет, поэтому сценарий «переход после отмены context» неприменим.

## Найденные тестами дефекты (исправлены)

1. Stage Manager оставлял этап «утверждённым», если git-коммит или обновление артефактов не удались. Теперь статус откатывается.
2. Stage Manager не был потокобезопасен (карта статусов без блокировки). Добавлен `sync.RWMutex`.
3. Перевод строки в заголовке или метаданных артефакта позволял подменить `status` и другие поля front-matter. Значения теперь однострочные, служебные и недопустимые ключи метаданных отклоняются.
4. Файлы с CRLF не читались (`нет YAML front-matter`). Теперь CRLF нормализуется при разборе.

## Интеграционные тесты (build tag `integration`)

Каталог `tests/integration`, запуск: `make test-integration` (`go test -race -tags=integration ./tests/integration/...`). Без тега эти файлы не компилируются и обычные `make test` / `make test-ci` не затрагивают.

Моков нет, кроме внешнего LLM API: настоящие git (CLI, `t.TempDir()`), `FileStore`/`TaskStore`, shell-раннер и LLM-клиент с кэшем; вместо провайдера — `httptest`-сервер, совместимый с OpenAI (JSON, SSE, ошибки 401/429/5xx, задержки). `gh` подменяется скриптом в `PATH`. Тесты пропускаются (`t.Skip`), если `git` или `go` не найдены. В `TestMain` git изолируется от глобальной конфигурации машины.

| Файл | Сценарии |
|------|----------|
| `workflow_test.go` | этапы Epic → Stories с настоящими коммитами; генерация кода через LLM-клиент, коммит, `go build` и `go test` результата; повтор из кэша; инвалидация кэша при правке артефакта; ошибка LLM не меняет репозиторий; контекст второй истории содержит код первой; откат статуса этапа при сбое git (`index.lock`) |
| `llm_test.go` | Chat, рассуждения, SSE-поток, retry на 500/503/429, отсутствие retry на 401, запасная модель, таймаут, отмена, кэш между перезапусками |
| `tasks_test.go` | ветки `feature/<id>` и возврат на исходную ветку, коллизия веток, синхронизация статусов с PR (fake `gh`), отсутствие `gh` |
| `shell_ci_test.go` | команды в каталоге проекта, ошибка сборки сгенерированного кода, виды ошибок, `StreamEx`, отмена, генерация CI с коммитом |
| `context_test.go` | контекст из настоящих артефактов и исходников, бюджет токенов |

Найденный дефект (исправлен): с настоящим git утверждение этапа без артефактов (и повторная генерация идентичного кода, например из кэша) завершалось ошибкой «нечего коммитить». Моки git это скрывали. Теперь `domain.ErrNothingToCommit` в Stage Manager и Code Generator не считается сбоем.
