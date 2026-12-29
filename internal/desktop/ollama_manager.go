// ollama_manager.go — жизненный цикл локального LLM-движка (Ollama) для
// десктопного приложения.
//
// OllamaManager запускает `ollama serve` субпроцессом с изолированными моделями
// (.workplace/ollama_models внутри workDir), выделенным портом 127.0.0.1:11435
// (чтобы не конфликтовать с системной установкой Ollama на 11434) и перенаправлением
// stdout/stderr в логгер приложения, после чего ожидает готовности polling'ом
// HTTP API. Stop() корректно завершает процесс: SIGINT на Unix (ollama успевает
// выгрузить модели), прямой Kill на Windows, с эскалацией до SIGKILL по истечении
// grace-периода.
//
// Тип не зависит от Wails runtime и GUI — проверяется обычным go test -race:
// бинарный путь, хост и логгер инжектируются через OllamaOptions. Платформенные
// атрибуты запуска вынесены в ollama_exec_{windows,unix}.go (build tags).
package desktop

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultOllamaHost — выделенный адрес и порт движка. Отличный от дефолтного
	// 11434, чтобы приложение работало параллельно с системной Ollama пользователя.
	DefaultOllamaHost = "127.0.0.1:11435"

	// DefaultOllamaReadyTimeout — сколько Start ждёт готовности `ollama serve`.
	// Первый запуск может быть медленным (распаковка бинарников, опрос GPU).
	DefaultOllamaReadyTimeout = 15 * time.Second

	// ollamaStopGrace — grace-период между сигналом остановки и SIGKILL в Stop.
	ollamaStopGrace = 5 * time.Second

	// ollamaPollInterval — интервал опроса готовности.
	ollamaPollInterval = 250 * time.Millisecond

	// ollamaProbeTimeout — таймаут одного HTTP-зонда готовности.
	ollamaProbeTimeout = 2 * time.Second
)

// ErrOllamaRunning — Start вызван у менеджера, который уже запущен.
var ErrOllamaRunning = errors.New("ollama: менеджер уже запущен")

// OllamaOptions — зависимости OllamaManager. Всё опционально: нулевая структура
// даёт рабочий дефолтный сценарий (бинарник из .workplace/bin, порт 11435).
type OllamaOptions struct {
	// BinaryPath — явный путь к бинарнику ollama. Пусто — ищем в
	// <workDir>/.workplace/bin/ollama(.exe).
	BinaryPath string

	// Host — адрес движка без схемы (0 — DefaultOllamaHost).
	Host string

	// ReadyTimeout — предел ожидания готовности HTTP API (0 — дефолт 15s).
	ReadyTimeout time.Duration

	// Logf — логгер приложения для вывода `ollama serve`. nil — os.Stdout
	// с префиксом [OLLAMA].
	Logf func(format string, args ...any)
}

// OllamaManager — состояние субпроцесса `ollama serve`: команда, канал
// завершения и каталог моделей. Все поля под mu: Start/Stop могут вызываться
// из разных потоков (GUI-колбэки Wails и сигнальный путь).
type OllamaManager struct {
	opts OllamaOptions

	mu        sync.Mutex
	cmd       *exec.Cmd
	done      chan struct{} // закрывается после возврата cmd.Wait()
	modelsDir string
}

// NewOllamaManager готовит менеджер, подставляя дефолты.
func NewOllamaManager(o OllamaOptions) *OllamaManager {
	if o.Host == "" {
		o.Host = DefaultOllamaHost
	}
	if o.ReadyTimeout <= 0 {
		o.ReadyTimeout = DefaultOllamaReadyTimeout
	}
	if o.Logf == nil {
		o.Logf = func(format string, args ...any) {
			fmt.Fprintf(os.Stdout, "[OLLAMA] "+format+"\n", args...)
		}
	}
	return &OllamaManager{opts: o}
}

// Start запускает `ollama serve` и ждёт готовности API.
//
// workDir — корень рабочего каталога приложения; внутри создаются .workplace/ollama_models
// (модели) и опрашивается .workplace/bin для бинарника, если BinaryPath не задан.
// ctx управляет только циклом ожидания готовности: его отмена прерывает polling,
// но не убивает процесс — жизненным циклом движка владеет менеджер (Stop).
func (m *OllamaManager) Start(ctx context.Context, workDir string) error {
	if workDir == "" {
		return errors.New("ollama: пустой workDir")
	}

	m.mu.Lock()
	if m.cmd != nil {
		m.mu.Unlock()
		return ErrOllamaRunning
	}
	m.mu.Unlock()

	// Каталог моделей: изоляция от системной установки Ollama и от других
	// рабочих каталогов приложения.
	modelsDir := filepath.Join(workDir, ".workplace", "ollama_models")
	if err := os.MkdirAll(modelsDir, 0o755); err != nil {
		return fmt.Errorf("ollama: каталог моделей %s: %w", modelsDir, err)
	}

	binPath, err := m.resolveBinary(workDir)
	if err != nil {
		return err
	}

	cmd := exec.Command(binPath, "serve")
	// CREATE_NO_WINDOW на Windows (ollama_exec_windows.go): без него у субпроцесса
	// GUI-приложения мигает консольное окно при каждом старте движка.
	setPlatformProcAttr(cmd)
	cmd.Env = append(os.Environ(),
		"OLLAMA_HOST="+m.opts.Host,
		"OLLAMA_MODELS="+modelsDir,
	)

	// os.Pipe (а не io.Pipe): *os.File отдаётся движку напрямую как fd ребёнка,
	// и cmd.Wait() не ждёт горoutine-копирований. Родительские write-концы
	// закрываются после Wait — это даёт EOF памперам.
	outR, outW, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("ollama: pipe stdout: %w", err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		outR.Close()
		outW.Close()
		return fmt.Errorf("ollama: pipe stderr: %w", err)
	}
	cmd.Stdout = outW
	cmd.Stderr = errW

	done := make(chan struct{})
	m.mu.Lock()
	if m.cmd != nil { // параллельный Start успел первым
		m.mu.Unlock()
		outR.Close()
		outW.Close()
		errR.Close()
		errW.Close()
		return ErrOllamaRunning
	}
	m.cmd = cmd
	m.done = done
	m.modelsDir = modelsDir
	m.mu.Unlock()

	// Памперы стартуют до Start, чтобы не потерять вывод при быстром падении.
	go m.pump(outR)
	go m.pump(errR)

	if err := cmd.Start(); err != nil {
		outR.Close()
		outW.Close()
		errR.Close()
		errW.Close()
		m.mu.Lock()
		m.cmd, m.done = nil, nil
		m.mu.Unlock()
		return fmt.Errorf("ollama: запуск %s serve: %w", binPath, err)
	}

	go func() {
		cmd.Wait() // reaping процесса и кода выхода
		outW.Close()
		errW.Close()
		close(done)
	}()

	m.logf("serve запущен (pid %d, models=%s)", cmd.Process.Pid, modelsDir)

	if err := m.waitReady(ctx, done); err != nil {
		// Движок не поднялся — убиваем сироту и сбрасываем состояние,
		// чтобы менеджер остался пригодным к повторному Start.
		m.abortStart()
		return err
	}
	m.logf("готов: %s", m.BaseURL())
	return nil
}

// Stop корректно останавливает движок: SIGINT на Unix (graceful shutdown моделей),
// прямой Kill на Windows, эскалация до SIGKILL по истечении grace-периода.
// Идемпотентен: повторный вызов и Stop без Start — no-op с nil.
func (m *OllamaManager) Stop() error {
	m.mu.Lock()
	cmd, done := m.cmd, m.done
	m.mu.Unlock()

	if cmd == nil || cmd.Process == nil {
		return nil // не запускался или уже остановлен
	}

	// На Unix `ollama serve` обрабатывает SIGINT и штатно завершается.
	// На Windows os.Interrupt — это CTRL_BREAK_EVENT для process group, которой
	// у GUI-приложения без CREATE_NEW_PROCESS_GROUP нет, поэтому сразу Kill.
	var signalErr error
	if runtime.GOOS == "windows" {
		signalErr = cmd.Process.Kill()
	} else {
		signalErr = cmd.Process.Signal(os.Interrupt)
	}
	if signalErr != nil && !errors.Is(signalErr, os.ErrProcessDone) {
		return fmt.Errorf("ollama: сигнал процессу %d: %w", cmd.Process.Pid, signalErr)
	}

	timer := time.NewTimer(ollamaStopGrace)
	defer timer.Stop()
	select {
	case <-done: // завершился штатно в пределах grace
	case <-timer.C:
		m.logf("процесс не завершился за %s — SIGKILL", ollamaStopGrace)
		if err := cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			return fmt.Errorf("ollama: kill процесса %d: %w", cmd.Process.Pid, err)
		}
		<-done // Wait уже reaped'ит процесс; памперы дойдут до EOF сами
	}

	m.mu.Lock()
	m.cmd, m.done = nil, nil
	m.mu.Unlock()
	m.logf("остановлен")
	return nil
}

// waitReady опрашивает http://<host>/api/version до первого 200 OK, отмены ctx
// или таймаута. Если процесс умер во время старта — падает сразу, не выжидая
// весь ReadyTimeout (хвост лога уже ушёл в логгер).
func (m *OllamaManager) waitReady(ctx context.Context, done chan struct{}) error {
	client := &http.Client{Timeout: ollamaProbeTimeout}
	url := "http://" + m.opts.Host + "/api/version"

	deadline := time.After(m.opts.ReadyTimeout)
	ticker := time.NewTicker(ollamaPollInterval)
	defer ticker.Stop()

	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return fmt.Errorf("ollama: запрос готовности: %w", err)
		}
		resp, err := client.Do(req)
		switch {
		case err == nil:
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		case ctx.Err() != nil: // ошибку Do вызвал наш ctx — не гоняем зонд дальше
			return fmt.Errorf("ollama: ожидание готовности отменено: %w", ctx.Err())
		}

		select {
		case <-deadline:
			return fmt.Errorf("ollama: сервер не ответил на %s за %s", url, m.opts.ReadyTimeout)
		case <-ctx.Done():
			return fmt.Errorf("ollama: ожидание готовности отменено: %w", ctx.Err())
		case <-done:
			return errors.New("ollama: процесс завершился до готовности (см. лог [OLLAMA] выше)")
		case <-ticker.C:
		}
	}
}

// resolveBinary находит бинарник ollama: явный BinaryPath либо .workplace/bin/
// внутри workDir (с .exe на Windows — CreateProcess не дописывает расширение сам,
// когда путь содержит разделители).
func (m *OllamaManager) resolveBinary(workDir string) (string, error) {
	candidates := []string{filepath.Join(workDir, ".workplace", "bin", ollamaExeName())}
	if m.opts.BinaryPath != "" {
		candidates = append([]string{m.opts.BinaryPath}, candidates...)
	}
	for _, p := range candidates {
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			return p, nil
		}
	}
	return "", fmt.Errorf("ollama: бинарник не найден (проверены: %s)", strings.Join(candidates, ", "))
}

// ollamaExeName — имя исполняемого файла с учётом платформы.
func ollamaExeName() string {
	if runtime.GOOS == "windows" {
		return "ollama.exe"
	}
	return "ollama"
}

// pump построчно перекладывает вывод субпроцесса в логгер и закрывает конец pipe.
func (m *OllamaManager) pump(r *os.File) {
	defer r.Close()
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		m.logf("%s", sc.Text())
	}
}

// abortStart — убивает процесс провалившегося Start и сбрасывает состояние
// менеджера: после неудачного запуска менеджер обязан быть пригодным к
// повторному использованию. Wait-горутина reaped'ит процесс сама; done
// закроется, но ссылающихся на него уже нет.
func (m *OllamaManager) abortStart() {
	m.mu.Lock()
	cmd := m.cmd
	m.cmd, m.done = nil, nil
	m.mu.Unlock()

	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill() // «уже мёртв» здесь не ошибка
	}
}

// logf — вывод в логгер приложения.
func (m *OllamaManager) logf(format string, args ...any) {
	m.opts.Logf(format, args...)
}

// Running — запущен ли движок сейчас.
func (m *OllamaManager) Running() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cmd != nil && m.cmd.ProcessState == nil // ProcessState != nil после Wait
}

// BaseURL — базовый URL API движка (совместим с OpenAI-клиентом: +"/v1").
func (m *OllamaManager) BaseURL() string {
	return "http://" + m.opts.Host
}

// ModelsDir — каталог изолированных моделей (пустой до первого Start).
func (m *OllamaManager) ModelsDir() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.modelsDir
}
