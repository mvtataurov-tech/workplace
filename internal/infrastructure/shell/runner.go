package shell

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
)

// DefaultTimeout — таймаут выполнения команды по умолчанию.
const DefaultTimeout = 5 * time.Minute

// maxLineSize — максимальная длина одной строки вывода при стриминге (1 МБ).
const maxLineSize = 1 << 20

// channelBuffer — буферизация каналов стриминга, чтобы медленный
// читатель не блокировал процесс надолго.
const channelBuffer = 64

// waitGracePeriod — сколько cmd.Wait ждёт завершения I/O-копирования после
// выхода процесса. Нужен, когда потомки команды (sleep, демоны) удерживают
// write-энд пайпов: exec.CommandContext убивает только сам shell, а Wait
// без этого запаса висел бы до естественного выхода всех наследников.
const waitGracePeriod = time.Second

// --- Типы ошибок ---------------------------------------------------------

// CommandNotFoundError — shell или сама команда не найдены:
// exec.ErrNotFound при запуске либо код возврата 127 от shell.
type CommandNotFoundError struct {
	Command string
}

func (e *CommandNotFoundError) Error() string {
	return fmt.Sprintf("shell: command not found: %s", e.Command)
}

// IsCommandNotFound проверяет, является ли ошибка «команда не найдена».
func IsCommandNotFound(err error) bool {
	var target *CommandNotFoundError
	return errors.As(err, &target) || errors.Is(err, exec.ErrNotFound)
}

// ExitError — команда завершилась с ненулевым кодом возврата.
type ExitError struct {
	Command  string
	ExitCode int
	Stderr   string // перехваченный stderr (только в режиме Run)
}

func (e *ExitError) Error() string {
	msg := fmt.Sprintf("shell: %q exited with code %d", e.Command, e.ExitCode)
	if trimmed := strings.TrimSpace(e.Stderr); trimmed != "" {
		msg += ": " + firstLine(trimmed)
	}
	return msg
}

// IsExitError проверяет, является ли ошибка ошибкой кода возврата.
func IsExitError(err error) bool {
	var target *ExitError
	return errors.As(err, &target)
}

// TimeoutError — команда не завершилась за отведённый таймаут.
type TimeoutError struct {
	Command string
	Timeout time.Duration
}

func (e *TimeoutError) Error() string {
	return fmt.Sprintf("shell: %q timed out after %s", e.Command, e.Timeout)
}

// IsTimeout проверяет, является ли ошибка таймаутом.
func IsTimeout(err error) bool {
	var target *TimeoutError
	return errors.As(err, &target)
}

// firstLine — первая строка текста (для компактных сообщений об ошибке).
func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// --- Безопасность команд (guard) -------------------------------------------
//
// Команда сборки уходит напрямую в /bin/sh -c: строка из конфига или ввода
// пользователя может содержать инъекцию («echo ok; rm -rf /») или опасный
// паттерн. Guard блокирует запуск до старта процесса и возвращает
// *SuspiciousCommandError — TUI показывает диалог подтверждения, а после
// «да» выполняет команду через RunConfirmed (или раннер с
// WithoutCommandGuard).

// ErrSuspiciousCommand — команда совпала с опасным паттерном и не была
// запущена без явного подтверждения пользователя.
var ErrSuspiciousCommand = errors.New("shell: подозрительная команда")

// SuspiciousCommandError — заблокированная guard'ом команда: имя команды
// и название сработавшего паттерна.
type SuspiciousCommandError struct {
	Command string // отправленная команда
	Reason  string // какой паттерн сработал
}

func (e *SuspiciousCommandError) Error() string {
	return fmt.Sprintf("shell: подозрительная команда %q (%s) — нужно подтверждение пользователя", e.Command, e.Reason)
}

// Unwrap — для errors.Is(err, ErrSuspiciousCommand).
func (e *SuspiciousCommandError) Unwrap() error { return ErrSuspiciousCommand }

// IsSuspiciousCommandErr проверяет, является ли ошибка блокировкой guard'а.
func IsSuspiciousCommandErr(err error) bool {
	var target *SuspiciousCommandError
	return errors.As(err, &target)
}

// suspiciousPatterns — опасные паттерны в shell-командах. Проверка идёт
// по всей строке (инъекция может прятаться после «;», «&&» и т.п.), а не
// только по префиксу.
var suspiciousPatterns = []struct {
	re   *regexp.Regexp
	name string
}{
	{regexp.MustCompile(`(?i)\brm\s+-{1,2}[A-Za-z]*[rf][A-Za-z]*\b`), "рекурсивное/принудительное удаление (rm -r/-f)"},
	{regexp.MustCompile(`(?i)\b(curl|wget)\b[^|;&\n]*\|\s*(sudo\s+)?(ba|z|k|da)?sh\b`), "конвейер загрузки в shell (curl/wget | sh)"},
	{regexp.MustCompile(`(?i)\bdd\b[^|;&\n]*\bof=/dev/`), "запись на блочное устройство (dd of=/dev/…)"},
	{regexp.MustCompile(`(?i)\bmkfs(\.\w+)?\b`), "создание файловой системы (mkfs)"},
}

// SuspiciousReason возвращает название паттерна, под который попала команда,
// или пустую строку, если команда чистая.
func SuspiciousReason(command string) string {
	for _, p := range suspiciousPatterns {
		if p.re.MatchString(command) {
			return p.name
		}
	}
	return ""
}

// IsSuspiciousCommand проверяет, требует ли команда подтверждения.
func IsSuspiciousCommand(command string) bool { return SuspiciousReason(command) != "" }

// --- Опции ---------------------------------------------------------------

// Option — опция конфигурации Runner.
type Option func(*Runner)

// WithTimeout задаёт таймаут выполнения команды (0 — без таймаута,
// только отмена через context). По умолчанию DefaultTimeout.
func WithTimeout(d time.Duration) Option {
	return func(r *Runner) { r.timeout = d }
}

// WithoutCommandGuard отключает guard подозрительных команд для всего раннера.
// Использовать осознанно: команды уже подтверждены пользователем или раннер
// обслуживает доверенный внутренний код.
func WithoutCommandGuard() Option {
	return func(r *Runner) { r.noGuard = true }
}

// --- Runner ---------------------------------------------------------------

// Runner — реализация ShellRunner на базе os/exec:
//   - команда выполняется через /bin/sh -c (unix) или cmd /C (windows);
//   - таймаут и отмена — через context (exec.CommandContext убивает процесс);
//   - стриминг — построчный, stdout и stderr в отдельных каналах;
//   - guard — блокировка подозрительных команд до запуска процесса.
type Runner struct {
	timeout time.Duration
	noGuard bool // guard отключён опцией WithoutCommandGuard
}

var _ ErrorShellRunner = (*Runner)(nil)

// NewShellRunner создаёт раннер shell-команд с указанными опциями.
func NewShellRunner(opts ...Option) *Runner {
	r := &Runner{timeout: DefaultTimeout}
	for _, opt := range opts {
		opt(r)
	}
	return r
}

// newCmd создаёт команду с shell, рабочей директорией и таймаутом.
// Возвращает команду, эффективный контекст (с таймаутом) и cancel.
func (r *Runner) newCmd(ctx context.Context, command, workDir string) (*exec.Cmd, context.Context, context.CancelFunc) {
	cancel := func() {}
	if r.timeout > 0 {
		var timeoutCancel context.CancelFunc
		ctx, timeoutCancel = context.WithTimeout(ctx, r.timeout)
		cancel = timeoutCancel
	}

	name, args := shellCommand(command)
	cmd := exec.CommandContext(ctx, name, args...)
	if workDir != "" {
		cmd.Dir = workDir
	}
	// Запас на завершение I/O после kill/выхода: потомки команды могут
	// держать пайпы открытыми (см. waitGracePeriod).
	cmd.WaitDelay = waitGracePeriod
	return cmd, ctx, cancel
}

// shellCommand — имя интерпретатора и аргументы для запуска команды.
func shellCommand(command string) (string, []string) {
	if runtime.GOOS == "windows" {
		return "cmd", []string{"/C", command}
	}
	return "/bin/sh", []string{"-c", command}
}

// checkGuard — guard команд: *SuspiciousCommandError, если команда совпала
// с опасным паттерном и запуск не подтверждён (guarded) либо guard раннера
// не отключён.
func (r *Runner) checkGuard(command string, guarded bool) error {
	if !guarded || r.noGuard {
		return nil
	}
	if reason := SuspiciousReason(command); reason != "" {
		return &SuspiciousCommandError{Command: command, Reason: reason}
	}
	return nil
}

// classify интерпретирует ошибку cmd.Wait(): таймаут, отмена,
// «команда не найдена» (код 127) или обычный ненулевой код возврата.
func (r *Runner) classify(ctx context.Context, command string, exitErr *exec.ExitError, stderr string) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		if errors.Is(ctxErr, context.DeadlineExceeded) {
			return &TimeoutError{Command: command, Timeout: r.timeout}
		}
		return fmt.Errorf("shell: %q: %w", command, ctxErr)
	}
	// По соглашению shell код 127 означает «command not found».
	if exitErr.ExitCode() == 127 {
		return &CommandNotFoundError{Command: command}
	}
	return &ExitError{Command: command, ExitCode: exitErr.ExitCode(), Stderr: stderr}
}

// --- Run ------------------------------------------------------------------

// Run выполняет команду до завершения, перехватывая stdout и stderr.
// Подозрительные команды блокируются guard'ом (*SuspiciousCommandError)
// до запуска процесса.
//
// При успехе возвращает результат с кодом 0. При ненулевом коде возврата
// возвращаются оба значения: результат (с заполненным ExitCode) и ошибку —
// *ExitError, *TimeoutError или *CommandNotFoundError.
func (r *Runner) Run(ctx context.Context, command, workDir string) (*ShellResult, error) {
	return r.run(ctx, command, workDir, true)
}

// RunConfirmed — как Run, но пропускает guard подозрительных команд:
// вызывать после явного подтверждения пользователя (диалог TUI, catch
// *SuspiciousCommandError через IsSuspiciousCommandErr).
func (r *Runner) RunConfirmed(ctx context.Context, command, workDir string) (*ShellResult, error) {
	return r.run(ctx, command, workDir, false)
}

func (r *Runner) run(ctx context.Context, command, workDir string, guarded bool) (*ShellResult, error) {
	if err := r.checkGuard(command, guarded); err != nil {
		return nil, err
	}

	start := time.Now()

	cmd, effCtx, cancel := r.newCmd(ctx, command, workDir)
	defer cancel()

	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf

	result := &ShellResult{Command: command}
	runErr := cmd.Run()

	result.Duration = time.Since(start)
	result.Stdout = stdoutBuf.String()
	result.Stderr = stderrBuf.String()

	if runErr != nil {
		var exitErr *exec.ExitError
		switch {
		case errors.As(runErr, &exitErr):
			result.ExitCode = exitErr.ExitCode()
			return result, r.classify(effCtx, command, exitErr, stderrBuf.String())
		case errors.Is(runErr, exec.ErrNotFound):
			// Не найден сам интерпретатор shell.
			return result, &CommandNotFoundError{Command: command}
		default:
			return result, fmt.Errorf("shell: %w", runErr)
		}
	}

	return result, nil
}

// --- Stream / StreamEx ------------------------------------------------------

// Stream запускает команду и отдаёт построчный stdout и stderr.
// Каналы закрываются после завершения процесса. Ошибку завершения
// (код возврата, таймаут) используйте StreamEx — здесь она отбрасывается,
// канал done просто вычитывается.
func (r *Runner) Stream(ctx context.Context, command, workDir string) (<-chan string, <-chan string, error) {
	stdoutCh, stderrCh, doneCh, err := r.StreamEx(ctx, command, workDir)
	if err != nil {
		return nil, nil, err
	}
	go func() { <-doneCh }()
	return stdoutCh, stderrCh, nil
}

// StreamEx запускает команду с построчным стримингом вывода и отдельным
// каналом ошибок завершения. Ошибка в возвращаемом значении (не в канале)
// означает, что процесс не запустился вовсе — в том числе блокировку guard'ом
// (*SuspiciousCommandError).
//
// Горутины чтения защищены отмены контекста: при отмене read-энды пайпов
// закрываются принудительно (потомки команды могут удерживать write-энд),
// сканеры получают EOF и завершаются — утечки горутин нет; cmd.Wait()
// вызывается строго после readers.Wait().
func (r *Runner) StreamEx(ctx context.Context, command, workDir string) (<-chan string, <-chan string, <-chan error, error) {
	if err := r.checkGuard(command, true); err != nil {
		return nil, nil, nil, err
	}

	cmd, effCtx, cancel := r.newCmd(ctx, command, workDir)

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, nil, nil, fmt.Errorf("shell: stdout pipe: %w", err)
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		cancel()
		_ = stdoutPipe.Close()
		return nil, nil, nil, fmt.Errorf("shell: stderr pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		cancel()
		_ = stdoutPipe.Close()
		_ = stderrPipe.Close()
		if errors.Is(err, exec.ErrNotFound) {
			return nil, nil, nil, &CommandNotFoundError{Command: command}
		}
		return nil, nil, nil, fmt.Errorf("shell: start %q: %w", command, err)
	}

	stdoutCh := make(chan string, channelBuffer)
	stderrCh := make(chan string, channelBuffer)
	doneCh := make(chan error, 1)

	// Сканеры читают пайпы построчно. Читатели должны завершиться до
	// cmd.Wait() — Wait закрывает пайпы.
	var readers sync.WaitGroup
	readers.Add(2)

	// scanGuarded читает один пайп и страхует его отмены контекста:
	// exec.CommandContext убивает только сам shell, а потомки команды (sleep,
	// демоны) могут удержать write-энд пайпов — тогда Scanner висел бы в Read
	// вечно (утечка горутин). При effCtx.Done() принудительно закрываем ОБА
	// read-энда: Read вернёт ошибку, сканер выйдет из Scan; ждём его
	// завершения, чтобы cmd.Wait() не гонялся с читателями. Повторный Close
	// безопасен — ошибка игнорируется.
	scanGuarded := func(pipe io.Reader, out chan<- string) {
		defer readers.Done()

		finished := make(chan struct{})
		go func() {
			scanLines(pipe, out)
			close(finished)
		}()

		select {
		case <-finished:
		case <-effCtx.Done():
			_ = stdoutPipe.Close()
			_ = stderrPipe.Close()
			<-finished // сканер гарантированно завершился
		}
	}
	go scanGuarded(stdoutPipe, stdoutCh)
	go scanGuarded(stderrPipe, stderrCh)

	// Ожидание завершения — в отдельной горутине: StreamEx возвращает
	// каналы сразу, иначе стриминг был бы блокирующим.
	go func() {
		readers.Wait() // cmd.Wait() — строго после всех читателей
		close(stdoutCh)
		close(stderrCh)

		waitErr := cmd.Wait()
		switch {
		case waitErr == nil:
			doneCh <- nil
		default:
			var exitErr *exec.ExitError
			switch {
			case errors.As(waitErr, &exitErr):
				doneCh <- r.classify(effCtx, command, exitErr, "")
			case errors.Is(waitErr, exec.ErrNotFound):
				doneCh <- &CommandNotFoundError{Command: command}
			default:
				doneCh <- fmt.Errorf("shell: %w", waitErr)
			}
		}
		cancel() // освобождаем ресурсы таймаута
	}()

	return stdoutCh, stderrCh, doneCh, nil
}

// scanLines читает поток построчно и отправляет строки в канал
// (завершающий CR убирается для CRLF-вывода). Канал закрывает вызывающая сторона.
func scanLines(pipe io.Reader, out chan<- string) {
	scanner := bufio.NewScanner(pipe)
	scanner.Buffer(make([]byte, 0, 64*1024), maxLineSize)
	for scanner.Scan() {
		out <- strings.TrimRight(scanner.Text(), "\r")
	}
	// Ошибки сканера (например, строка длиннее maxLineSize или закрытый
	// пайп при отмене) считаются концом потока: команда всё равно дойдёт
	// до Wait().
}
