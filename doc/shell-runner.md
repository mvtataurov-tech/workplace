# Shell Runner — требования (v1.4, День 11–12)

> Часть документа требований проекта [workplace](../README.md).
> Общие требования: [requirements.md](requirements.md).

Shell Runner выполняет команды сборки и деплоя из прикладного слоя и TUI:
блокирующий режим (`Run`) и построчный стриминг вывода (`Stream`)
со стримом stdout/stderr в code_view панель.

---

## Интерфейс

```go
// internal/infrastructure/shell/provider.go

type ShellRunner interface {
    Run(ctx context.Context, command, workDir string) (*ShellResult, error)
    Stream(ctx context.Context, command, workDir string) (<-chan string, <-chan string, error)
}

// Расширение для TUI: третий канал — ошибка завершения
type ErrorShellRunner interface {
    ShellRunner
    StreamEx(ctx context.Context, command, workDir string) (stdout, stderr <-chan string, done <-chan error, err error)
}
```

`ShellResult`: `Command`, `Stdout`, `Stderr`, `ExitCode`, `Duration`.

---

## Требования

| ID | Требование |
|----|------------|
| SR-01 | `Run(ctx, command, workDir)` выполняет команду блокирующе и возвращает перехваченные stdout/stderr, код возврата и длительность |
| SR-02 | `Stream(ctx, command, workDir)` запускает команду и отдаёт **построчный** stdout и stderr через отдельные каналы; каналы закрываются после завершения процесса |
| SR-03 | Команда выполняется через `/bin/sh -c` (unix) / `cmd /C` (windows); поддерживается произвольный синтаксис shell (`&&`, пайпы, редиректы) |
| SR-04 | Рабочая директория задаётся параметром `workDir`; пустая строка — текущая директория процесса |
| SR-05 | Таймаут: `WithTimeout(d)` (по умолчанию 5 минут); по истечении процесс убивается через `exec.CommandContext`, возвращается `*TimeoutError` |
| SR-06 | Отмена: `context.WithCancel` прерывает процесс; канал `done` получает ошибку отмены |
| SR-07 | Ошибка «command not found»: `exec.ErrNotFound` при запуске **или** код возврата 127 от shell → `*CommandNotFoundError`, возвращается сразу из `Stream`/`Run` |
| SR-08 | Ненулевой код возврата: `Run` возвращает результат **и** `*ExitError{Command, ExitCode, Stderr}`; в `StreamEx` ошибка приходит через канал `done` |
| SR-09 | Строки длиннее 1 МБ не роняют стример (буфер сканера ограничен); CRLF нормализуется |
| SR-10 | Читатели пайпов гарантированно завершаются до `cmd.Wait()` (Wait закрывает пайпы) — гонки исключены |

### Интеграция с TUI

| ID | Требование |
|----|------------|
| SR-11 | Клавиша **`b`** запускает сборку (команда из `WORKPLACE_BUILD_CMD`, иначе `go build ./...`); chat-команды **`build [cmd]`**, **`:build [cmd]`**, **`собрать [cmd]`** — своя команда |
| SR-12 | Вывод стримится в **code_view панель** (`internal/ui/build.go`): stdout обычным, stderr красным; индикатор «● выполняется…»; итог «✓ готово за …» / «✗ ошибка» |
| SR-13 | `Esc` во время выполнения — отмена команды (process kill через context); `c` после завершения — возврат в чат; `b` — перезапуск |
| SR-14 | Сообщения стриминга обрабатываются независимо от фокуса (стрим продолжается при переключении на сайдбар) |

---

## Архитектура

```
internal/infrastructure/shell/
├── provider.go   — интерфейс ShellRunner + ErrorShellRunner, ShellResult
└── runner.go     — Runner (os/exec): Run, Stream, StreamEx,
                    ошибки ExitError / TimeoutError / CommandNotFoundError

internal/ui/build.go — BuildModel: pump-горутинки → tea.Msg
                       (buildLineMsg / buildDoneMsg), code_view панель
```

Поток данных при стриминге:

```
sh -c "<command>" ──stdout pipe──▶ scanner ──▶ stdoutCh ─┐
                    stderr pipe──▶ scanner ──▶ stderrCh ─┼─▶ pump (chan tea.Msg) ─▶ bubbletea Update
                    cmd.Wait()  ─────────────▶ doneCh  ─┘        ▲
                                                    buildDoneMsg │ wg.Wait()
```

---

## Пример использования

```go
runner := shell.NewShellRunner(shell.WithTimeout(2 * time.Minute))

// Блокирующий режим.
result, err := runner.Run(ctx, "npm run build", "/path/to/project")
if shell.IsExitError(err) {
    log.Printf("build failed: exit %d", result.ExitCode)
}

// Стриминг.
stdout, stderr, err := runner.Stream(ctx, "npm run build", "/path/to/project")
for line := range stdout {
    fmt.Println(line)
}
```
---

## Тесты (`runner_test.go`)

- `TestShellRun` — блокирующее выполнение, перехват stdout
- `TestShellStream` — построчный стриминг и закрытие каналов
- `TestShellStreamStderr` / `TestShellStreamMultipleLines` — stderr и порядок строк
- `TestShellRunExitCode` — `*ExitError`, код возврата в результате
- `TestShellCommandNotFound` — код 127 → `IsCommandNotFound`
- `TestShellTimeout` — `WithTimeout(100ms)` + `sleep 5` → `IsTimeout`
- `TestShellStreamCancel` — отмена через context, ошибка в канале done
- `TestShellWorkDir` — выполнение в заданной директории

UI (`build_test.go`): стриминг строк в панель, ошибка запуска,
отрисовка View, разбор chat-команд, команда из окружения.

---

## Критерии успеха

- [x] Команды выполняются (Run/Stream через sh -c)
- [x] Стриминг работает (построчно, stdout/stderr раздельно)
- [x] Ошибки обрабатываются (not found / exit code / timeout / cancel)
- [x] Интеграция с TUI (клавиша `b`, chat-команды, вывод в code_view)
- [x] Документация в doc/ обновлена
- [x] Скрипты запуска готовы (`scripts/run.sh`, `scripts/test.sh`)
