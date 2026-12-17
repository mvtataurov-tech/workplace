package ui

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/shell"
)

// DefaultBuildCommand — команда сборки по умолчанию, если не задана другая.
const DefaultBuildCommand = "go build ./..."

// maxBuildLines — максимум строк вывода в code_view панели
// (старые строки отсекаются, чтобы панель не росла бесконечно).
const maxBuildLines = 1000

// pumpBuffer — буферизация канала-насоса между горутинами shell и bubbletea.
const pumpBuffer = 256

// --- Сообщения bubbletea ---------------------------------------------------

// buildLineMsg — одна строка вывода команды (stdout или stderr).
type buildLineMsg struct {
	line  string
	isErr bool // true — строка из stderr
}

// buildDoneMsg — команда завершилась: ошибка завершения (nil при успехе)
// и длительность выполнения.
type buildDoneMsg struct {
	err      error
	duration time.Duration
}

// --- Стили code_view панели -------------------------------------------------

var (
	// stderrLineStyle — цвет строк stderr (красный).
	stderrLineStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("#f7768e"))

	// okLineStyle — индикатор и итог успешного выполнения (зелёный).
	okLineStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("#9ece6a"))

	// failLineStyle — итоговая строка ошибки (красный).
	failLineStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("#f7768e"))

	// runningLineStyle — индикатор «выполняется» (акцентный, жирный).
	runningLineStyle = lipgloss.NewStyle().Bold(true).Foreground(accentColor)
)

// buildLine — одна строка вывода команды в истории панели.
type buildLine struct {
	text  string
	isErr bool
}

// BuildModel — code_view панель: потоковое выполнение shell-команды
// (сборка, деплой) через Shell Runner. Показывает построчный stdout/stderr,
// индикатор выполнения и итог (код возврата / ошибка).
type BuildModel struct {
	runner    shell.ErrorShellRunner // раннер с каналом ошибок завершения
	command   string                 // текущая команда
	workDir   string                 // рабочая директория
	lines     []buildLine            // история вывода
	running   bool                   // идёт ли выполнение
	exitErr   error                  // ошибка завершения (nil при успехе)
	duration  time.Duration          // длительность выполнения
	startedAt time.Time              // момент запуска
	cancel    context.CancelFunc     // отмена выполняющейся команды
	pump      chan tea.Msg           // насос сообщений от горутин shell
}

// NewBuildModel создаёт code_view панель сборки. Если runner не реализует
// ErrorShellRunner (или равен nil), используется стандартный Shell Runner.
func NewBuildModel(runner shell.ShellRunner) BuildModel {
	r, ok := runner.(shell.ErrorShellRunner)
	if !ok || r == nil {
		r = shell.NewShellRunner()
	}
	return BuildModel{runner: r}
}

// Running — выполняется ли сейчас команда.
func (b *BuildModel) Running() bool { return b.running }

// HasOutput — есть ли у панели вывод или итог последнего выполнения.
func (b *BuildModel) HasOutput() bool { return len(b.lines) > 0 || b.exitErr != nil }

// Command возвращает последнюю запущенную команду.
func (b *BuildModel) Command() string { return b.command }

// Start запускает команду и возвращает команду bubbletea, которая доставит
// первое сообщение потока (строку вывода или завершение). Последующие
// сообщения доставляет Update через nextMsgCmd. Пустая команда заменяется
// DefaultBuildCommand, пустой workDir — «.».
func (b *BuildModel) Start(command, workDir string) tea.Cmd {
	command = strings.TrimSpace(command)
	if command == "" {
		command = DefaultBuildCommand
	}
	if workDir == "" {
		workDir = "."
	}

	// Повторный запуск во время выполнения — игнорируем.
	if b.running {
		return nil
	}

	b.command = command
	b.workDir = workDir
	b.lines = nil
	b.exitErr = nil
	b.duration = 0
	b.running = true
	b.startedAt = time.Now()

	// Состояние модели меняем синхронно (в горутине Update), а команда
	// bubbletea работает только с локальными копиями — без гонок.
	runner := b.runner
	startedAt := b.startedAt
	ctx, cancel := context.WithCancel(context.Background())
	pump := make(chan tea.Msg, pumpBuffer)
	b.pump = pump
	b.cancel = cancel

	return func() tea.Msg {
		stdoutCh, stderrCh, doneCh, err := runner.StreamEx(ctx, command, workDir)
		if err != nil {
			// Процесс даже не запустился (команда не найдена и т.п.).
			cancel()
			return buildDoneMsg{err: err, duration: time.Since(startedAt)}
		}

		// Насос: две горутины-читателя пишут строки в pump; после их
		// завершения внешняя горутина отправляет buildDoneMsg и закрывает
		// pump. Важно: wait и отправка — В ТЕЛЕ внешней горутины, иначе
		// defer close(pump) сработал бы сразу и читатели упали бы
		// с «send on closed channel».
		go func() {
			defer close(pump)

			var readers sync.WaitGroup
			readers.Add(2)
			go func() {
				defer readers.Done()
				for line := range stdoutCh {
					pump <- buildLineMsg{line: line}
				}
			}()
			go func() {
				defer readers.Done()
				for line := range stderrCh {
					pump <- buildLineMsg{line: line, isErr: true}
				}
			}()

			readers.Wait()
			pump <- buildDoneMsg{err: <-doneCh, duration: time.Since(startedAt)}
		}()

		// Первое сообщение доставляем сразу из команды bubbletea.
		msg, ok := <-pump
		if !ok {
			return buildDoneMsg{}
		}
		return msg
	}
}

// Cancel отменяет выполняющуюся команду через context: процесс убивается,
// канал done получает ошибку отмены.
func (b *BuildModel) Cancel() {
	if b.running && b.cancel != nil {
		b.cancel()
	}
}

// Update обрабатывает сообщения панели: строки вывода и завершение команды.
func (b *BuildModel) Update(msg tea.Msg) (BuildModel, tea.Cmd) {
	switch msg := msg.(type) {
	case buildLineMsg:
		b.lines = append(b.lines, buildLine{text: msg.line, isErr: msg.isErr})
		if len(b.lines) > maxBuildLines {
			b.lines = b.lines[len(b.lines)-maxBuildLines:]
		}
		return *b, b.nextMsgCmd()

	case buildDoneMsg:
		b.running = false
		b.exitErr = msg.err
		if msg.duration > 0 {
			b.duration = msg.duration
		}
		b.cancel = nil
		b.pump = nil
		return *b, nil
	}

	return *b, nil
}

// nextMsgCmd — команда чтения следующего сообщения из насоса.
func (b *BuildModel) nextMsgCmd() tea.Cmd {
	pump := b.pump
	if pump == nil {
		return nil
	}
	return func() tea.Msg {
		msg, ok := <-pump
		if !ok {
			return buildDoneMsg{}
		}
		return msg
	}
}

// parseBuildCommand разбирает chat-команду запуска сборки:
//
//	"build" / ":build" / "собрать"          — команда по умолчанию;
//	"build npm run build"                   — своя команда;
//	":build go test ./..."                  — своя команда с двоеточием;
//	"собрать make deploy"                   — русскоязычный вариант.
func parseBuildCommand(input string) (string, bool) {
	s := strings.TrimSpace(input)
	lower := strings.ToLower(s)

	for _, prefix := range []string{"build ", ":build ", "собрать "} {
		if strings.HasPrefix(lower, prefix) {
			rest := strings.TrimSpace(s[len(prefix):])
			if rest == "" {
				rest = DefaultBuildCommand
			}
			return rest, true
		}
	}

	switch lower {
	case "build", ":build", "собрать":
		return DefaultBuildCommand, true
	}
	return "", false
}

// defaultBuildCommand — команда сборки из переменной окружения
// WORKPLACE_BUILD_CMD либо DefaultBuildCommand.
func defaultBuildCommand() string {
	if v := strings.TrimSpace(os.Getenv("WORKPLACE_BUILD_CMD")); v != "" {
		return v
	}
	return DefaultBuildCommand
}

// View отрисовывает code_view панель сборки.
//
// Параметры:
//   - width, height — доступные размеры;
//   - focused — находится ли фокус на панели (рамка акцентная).
func (b BuildModel) View(width, height int, focused bool) string {
	if width < 10 {
		width = 10
	}

	var sb strings.Builder

	// Заголовок: команда + индикатор выполнения / итог.
	sb.WriteString(titleStyle.Render("Build — " + b.command))
	switch {
	case b.running:
		sb.WriteString("  " + runningLineStyle.Render("● выполняется…"))
	case b.exitErr == nil && len(b.lines) > 0:
		sb.WriteString("  " + okLineStyle.Render(fmt.Sprintf("✓ готово за %s", b.duration.Round(100*time.Millisecond))))
	}
	sb.WriteString("\n")

	// Подсказка внизу после завершения.
	showHint := !b.running && (b.exitErr != nil || len(b.lines) > 0)

	// Область строк: заголовок (1), подсказка (1, опционально), рамка (2).
	bodyHeight := height - 4
	if showHint {
		bodyHeight--
	}
	if bodyHeight < 1 {
		bodyHeight = 1
	}

	if len(b.lines) == 0 && b.running {
		sb.WriteString(hintStyle.Render("  ожидание вывода…"))
	} else {
		// Берём последние строки, помещающиеся в область.
		start := 0
		if len(b.lines) > bodyHeight {
			start = len(b.lines) - bodyHeight
		}
		for _, l := range b.lines[start:] {
			style := messageStyle
			if l.isErr {
				style = stderrLineStyle
			}
			sb.WriteString(style.Render(l.text))
			sb.WriteString("\n")
		}
	}

	// Итог: ошибка завершения.
	if !b.running && b.exitErr != nil {
		sb.WriteString(failLineStyle.Render("  ✗ " + b.exitErr.Error()))
	}

	// Подсказка управления после завершения.
	if showHint {
		sb.WriteString(hintStyle.Render("  b — перезапуск · c — вернуться в чат"))
	}

	// Рамка панели: акцентная при фокусе, серая иначе (общая с чатом).
	style := chatBorderStyle
	if focused {
		style = chatFocusedStyle
	}
	return style.Width(width).Render(sb.String())
}
