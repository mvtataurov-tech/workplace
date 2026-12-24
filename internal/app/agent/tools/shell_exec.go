package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/mvtataurov-tech/workplace/internal/app/agent"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/shell"
)

// Значения таймаута и лимита вывода shell_exec.
const (
	defaultShellTimeout = 60 * time.Second
	maxShellTimeout     = 10 * time.Minute

	// ShellOutputLimit — лимит вывода одного потока (stdout или stderr): 100 КБ.
	// При превышении дальнейшее добавление прекращается и выставляется пометка
	// [output truncated]. Каналы при этом вычитываются до конца: иначе горутина
	// чтения раннера заблокируется на отправке, а cmd.Wait() — на читателях.
	ShellOutputLimit = 100 * 1024

	// OutputTruncatedMarker — пометка усечения вывода.
	OutputTruncatedMarker = "\n[output truncated]"
)

// StreamShellRunner — узкий интерфейс стримингового выполнения shell-команд
// (AGENT-SHELL-01). Удовлетворяется shell.ErrorShellRunner (*shell.Runner):
// stdout и stderr стримятся раздельно, ошибка завершения приходит отдельным
// каналом; отмена через ctx убивает процесс.
type StreamShellRunner interface {
	StreamEx(ctx context.Context, command, workDir string) (stdout, stderr <-chan string, done <-chan error, err error)
}

var _ StreamShellRunner = (*shell.Runner)(nil)

// ShellExecutor — интерфейс «сырого» выполнения команды (git_status/diff/log,
// file_search). Удовлетворяется *shell.Runner (Run).
type ShellExecutor interface {
	Run(ctx context.Context, command, workDir string) (*shell.ShellResult, error)
}

var _ ShellExecutor = (*shell.Runner)(nil)

// ShellExecTool — выполнение shell-команд через существующий ShellRunner:
// построчный стриминг stdout/stderr, лимит вывода 100 КБ на поток, таймаут
// и отмена через context, whitelist базовых команд (AGENT-SHELL-01).
type ShellExecTool struct {
	RootDir string // корень проекта (каталог по умолчанию и база для workdir)
	Runner  StreamShellRunner

	// AllowedCommands — whitelist базовых команд (первое слово каждого сегмента
	// командной строки; из AgentConfig.AllowedCommands). Пустой список — разрешены все.
	AllowedCommands []string
}

// NewShellExecTool создаёт инструмент выполнения команд.
func NewShellExecTool(rootDir string, runner StreamShellRunner) *ShellExecTool {
	return &ShellExecTool{RootDir: rootDir, Runner: runner}
}

// Name — имя инструмента.
func (t *ShellExecTool) Name() string { return "shell_exec" }

// Description — описание для LLM.
func (t *ShellExecTool) Description() string {
	return "Выполняет shell-команду в каталоге проекта и возвращает stdout, stderr, " +
		"exit_code и длительность. Параметры: command — команда; workdir — рабочий каталог " +
		"(необязательно); timeout — таймаут в секундах (по умолчанию 60). " +
		"Вывод каждого потока ограничен 100 КБ (при превышении — пометка [output truncated])."
}

// Parameters — JSON Schema аргументов.
func (t *ShellExecTool) Parameters() agent.Schema {
	return agent.Schema{
		Type: "object",
		Properties: map[string]*agent.Property{
			"command": {Type: "string", Description: "Shell-команда для выполнения"},
			"workdir": {Type: "string", Description: "Рабочий каталог от корня проекта (необязательно)"},
			"timeout": {Type: "integer", Description: "Таймаут в секундах (по умолчанию 60, максимум 600)"},
		},
		Required: []string{"command"},
	}
}

// firstWord — первое слово строки (для сообщений об ошибке).
func firstWord(s string) string {
	parts := strings.FieldsFunc(s, func(r rune) bool {
		return strings.ContainsRune(" \t\r\n|;&()<>", r)
	})
	if len(parts) == 0 {
		return ""
	}
	return parts[0]
}

// commandAllowed проверяет команду по whitelist (AGENT-SEC-01). Команда
// разбивается на сегменты по разделителям shell (|, &, ;, перевод строки)
// и подстановкам (`$, () <>): КАЖДЫЙ сегмент обязан начинать с разрешённой
// команды — иначе инъекция вида «ls; rm -rf /» обходила бы проверку по первому слову.
func (t *ShellExecTool) commandAllowed(command string) bool {
	if len(t.AllowedCommands) == 0 {
		return true
	}
	for _, seg := range strings.FieldsFunc(command, func(r rune) bool {
		return strings.ContainsRune("|;&\n\r`$()<>", r)
	}) {
		base := firstWord(seg)
		if base == "" {
			continue // пустой сегмент (например, между «&&») — проверять нечего
		}
		ok := false
		for _, allowed := range t.AllowedCommands {
			a := strings.TrimSpace(allowed)
			if a != "" && (a == base || a == command) {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	return true
}

// streamData — результат вычитывания одного потока.
type streamData struct {
	text      string
	truncated bool
}

// collectStream вычитывает канал строк до закрытия, ограничивая объём
// ShellOutputLimit байт. Чтение всегда до конца (даже после лимита) — иначе
// горутина чтения раннера зависнет на отправке и cmd.Wait() не вернётся.
func collectStream(ch <-chan string) streamData {
	var sb strings.Builder
	truncated := false
	for line := range ch {
		if sb.Len()+len(line)+1 <= ShellOutputLimit {
			sb.WriteString(line)
			sb.WriteByte('\n')
			continue
		}
		truncated = true
	}
	return streamData{text: strings.TrimRight(sb.String(), "\n"), truncated: truncated}
}

// Execute выполняет команду со стримингом вывода через ShellRunner.StreamEx.
func (t *ShellExecTool) Execute(ctx context.Context, args map[string]any) (*agent.ToolResult, error) {
	command, err := argString(args, "command")
	if err != nil {
		return nil, err
	}
	if t.Runner == nil {
		return nil, fmt.Errorf("tools: shell_exec: StreamShellRunner не задан")
	}

	// Whitelist команд (AGENT-SEC-01): блокировка до запуска процесса.
	if !t.commandAllowed(command) {
		return &agent.ToolResult{
			Output: fmt.Sprintf("shell_exec: команда %q не разрешена — базовая команда %q отсутствует "+
				"в whitelist (разрешены: %s)", command, firstWord(command),
				strings.Join(t.AllowedCommands, ", ")),
			IsError: true,
		}, nil
	}

	timeout := defaultShellTimeout
	if v, ok := argInt(args, "timeout"); ok && v > 0 {
		timeout = time.Duration(v) * time.Second
		if timeout > maxShellTimeout {
			timeout = maxShellTimeout
		}
	}

	workDir := t.RootDir // каталог проекта по умолчанию
	if s, e := argString(args, "workdir"); e == nil && strings.TrimSpace(s) != "" {
		resolved, jerr := SafeJoin(t.RootDir, s)
		if jerr != nil {
			return &agent.ToolResult{
				Output:  fmt.Sprintf("shell_exec: %v", jerr),
				IsError: true,
			}, nil
		}
		workDir = resolved
	}

	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	start := time.Now()
	stdoutCh, stderrCh, doneCh, startErr := t.Runner.StreamEx(runCtx, command, workDir)
	if startErr != nil {
		// Процесс не запустился вовсе: команда/интерпретатор не найдены,
		// блокировка guard'а и т.п.
		return shellFailureResult(command, startErr, timeout, time.Since(start)), nil
	}

	// Оба потока вычитываются КОНКУРЕНТНО: последовательное чтение могло бы
	// взаимно заблокировать раннер (полный буфер stderr при незабранном stdout).
	var outData, errData streamData
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); outData = collectStream(stdoutCh) }()
	go func() { defer wg.Done(); errData = collectStream(stderrCh) }()
	wg.Wait()

	doneErr := <-doneCh // значение уже отправлено или придёт немедленно
	duration := time.Since(start)

	exitCode := 0
	var exitErr *shell.ExitError
	if doneErr != nil && errors.As(doneErr, &exitErr) {
		exitCode = exitErr.ExitCode
	}

	return assembleShellResult(command, outData, errData, doneErr, exitCode, timeout, duration), nil
}

// shellFailureResult — результат для ошибки запуска процесса (StreamEx вернул
// ошибку до старта): команда не найдена и т.п.
func shellFailureResult(command string, startErr error, timeout time.Duration, duration time.Duration) *agent.ToolResult {
	return &agent.ToolResult{
		Output:  shellErrorNote(command, startErr, timeout),
		IsError: true,
		Metadata: map[string]any{
			"exit_code":   -1,
			"duration_ms": duration.Milliseconds(),
			"truncated":   false,
		},
	}
}

// shellErrorNote — понятное для LLM сообщение об ошибке выполнения.
func shellErrorNote(command string, doneErr error, timeout time.Duration) string {
	switch {
	case shell.IsCommandNotFound(doneErr):
		return fmt.Sprintf("shell_exec: команда не найдена (%s). Проверь имя команды "+
			"и её установку в PATH — доступные бинарники можно проверить через `command -v <имя>`.", command)
	case shell.IsTimeout(doneErr):
		return fmt.Sprintf("shell_exec: таймаут %s — процесс остановлен. Увеличь timeout "+
			"или разбей работу на более короткие шаги.", timeout)
	case errors.Is(doneErr, context.Canceled):
		return "shell_exec: команда отменена (context)."
	default:
		return fmt.Sprintf("shell_exec: ошибка выполнения: %v", doneErr)
	}
}

// assembleShellResult собирает итоговый ToolResult из потоков и ошибки завершения.
func assembleShellResult(command string, outData, errData streamData, doneErr error, exitCode int, timeout time.Duration, duration time.Duration) *agent.ToolResult {
	var sb strings.Builder
	sb.WriteString(outData.text)
	if outData.truncated {
		sb.WriteString(OutputTruncatedMarker)
	}
	if errData.text != "" || errData.truncated {
		if sb.Len() > 0 {
			sb.WriteString("\n")
		}
		sb.WriteString("[stderr]\n")
		sb.WriteString(errData.text)
		if errData.truncated {
			sb.WriteString(OutputTruncatedMarker)
		}
	}

	isErr := doneErr != nil || exitCode != 0
	output := strings.TrimSpace(sb.String())

	// Предметная ошибка — добавляем понятную заметку для LLM.
	if doneErr != nil {
		note := shellErrorNote(command, doneErr, timeout)
		if output != "" {
			output = note + "\n" + output
		} else {
			output = note
		}
	}
	if output == "" && isErr {
		output = fmt.Sprintf("shell_exec: команда завершилась с кодом %d (вывод пуст)", exitCode)
	}
	if output == "" {
		output = "(пустой вывод)"
	}

	return &agent.ToolResult{
		Output:  output,
		IsError: isErr,
		Metadata: map[string]any{
			"exit_code":   exitCode,
			"duration_ms": duration.Milliseconds(),
			"truncated":   outData.truncated || errData.truncated,
		},
	}
}
