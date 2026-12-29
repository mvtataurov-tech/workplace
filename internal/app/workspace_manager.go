// Package app — менеджер воркспейсов: переключение контекста приложения
// (рабочая директория проекта) «на лету» без перезапуска сервера.
//
// WorkspaceManager хранит текущий WorkDir и ссылки на активные инстансы
// сервисов (GitManager, FileStore, TaskStore). StageManager и TaskService
// ссылаются на те же инстансы хранилищ, поэтому перепривязка путей
// внутри хранилищ переключает и их — пересоздавать связку не нужно.
//
// SwitchWorkspace(newPath) выполняет четыре шага:
//  1. Отменяет контекст текущего «поколения» фоновых задач (сборки,
//     сессии агента производят свои контексты от BackgroundContext),
//     чтобы активные SSE-стримы корректно оборвались с context canceled;
//  2. Ждёт завершения отслеживаемых операций (Track) с таймаутом
//     DefaultSwitchWaitTimeout (5 секунд) — просрочившиеся операции не
//     блокируют переключение навсегда, но логируются;
//  3. Перепривязывает инстансы сервисов к newPath (git.SetPath,
//     хранилища → <newPath>/.workplace);
//  4. Обновляет внутреннее состояние и создаёт новое поколение контекста,
//     затем уведомляет слушателей (веб-слой: rebind агента/сборки,
//     инвалидация кэшей, SSE-событие).
package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/git"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/storage"
)

// DefaultSwitchWaitTimeout — сколько SwitchWorkspace ждёт завершения
// фоновых операций после отмены их контекста.
const DefaultSwitchWaitTimeout = 5 * time.Second

// WorkspaceDeps — активные инстансы сервисов, привязанные к воркспейсу.
// Все поля могут быть nil (сервис выключен) — перепривязка пропускается.
type WorkspaceDeps struct {
	Git       *git.GitManager
	Artifacts *storage.FileStore
	TaskStore *storage.TaskStore
}

// switchListener уведомляется о завершённом переключении (старый каталог,
// новый). Вызывается вне блокировки менеджера.
type switchListener func(oldDir, newDir string)

// WorkspaceManager — менеджер воркспейсов: текущий WorkDir, инстансы
// сервисов и поколение фоновых задач.
type WorkspaceManager struct {
	mu          sync.Mutex
	dir         string
	deps        WorkspaceDeps
	wg          sync.WaitGroup // отслеживаемые фоновые операции (сборки, сессии агента)
	genCtx      context.Context
	cancelGen   context.CancelFunc
	listeners   []switchListener
	waitTimeout time.Duration
	log         *slog.Logger
}

// NewWorkspaceManager создаёт менеджер воркспейсов: текущий каталог dir,
// сервисы — deps. Путь нормализуется через filepath.Abs.
func NewWorkspaceManager(dir string, deps WorkspaceDeps) *WorkspaceManager {
	if abs, err := filepath.Abs(strings.TrimSpace(dir)); err == nil {
		dir = abs
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &WorkspaceManager{
		dir:         dir,
		deps:        deps,
		genCtx:      ctx,
		cancelGen:   cancel,
		waitTimeout: DefaultSwitchWaitTimeout,
		log:         slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

// SetWaitTimeout задаёт таймаут ожидания фоновых операций при переключении
// (<= 0 — DefaultSwitchWaitTimeout). Используется в тестах.
func (m *WorkspaceManager) SetWaitTimeout(d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if d <= 0 {
		d = DefaultSwitchWaitTimeout
	}
	m.waitTimeout = d
}

// SetLogger задаёт журнал менеджера (nil игнорируется).
func (m *WorkspaceManager) SetLogger(l *slog.Logger) {
	if l != nil {
		m.log = l
	}
}

// Dir возвращает текущий каталог воркспейса.
func (m *WorkspaceManager) Dir() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.dir
}

// Git возвращает активный git-менеджер (может быть nil).
func (m *WorkspaceManager) Git() *git.GitManager {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.deps.Git
}

// Artifacts возвращает активное хранилище артефактов (может быть nil).
func (m *WorkspaceManager) Artifacts() *storage.FileStore {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.deps.Artifacts
}

// TaskStore возвращает активное хранилище задач (может быть nil).
func (m *WorkspaceManager) TaskStore() *storage.TaskStore {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.deps.TaskStore
}

// OnSwitch регистрирует слушателя переключения: вызывается после успешного
// SwitchWorkspace с (старым, новым) каталогом. Слушатели выполняются вне
// блокировки менеджера и могут безопасно вызывать его методы.
func (m *WorkspaceManager) OnSwitch(fn switchListener) {
	if fn == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.listeners = append(m.listeners, fn)
}

// BackgroundContext возвращает контекст текущего поколения фоновых задач.
// Контекст отменяется при переключении воркспейса: сборки и сессии агента,
// производные от него, обрываются с context canceled.
func (m *WorkspaceManager) BackgroundContext() context.Context {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.genCtx
}

// Track регистрирует активную фоновую операцию: SwitchWorkspace ждёт все
// отслеживаемые операции (с таймаутом) перед перепривязкой сервисов.
// Возвращает функцию завершения (идемпотентна).
func (m *WorkspaceManager) Track() func() {
	m.mu.Lock()
	m.wg.Add(1)
	m.mu.Unlock()
	var once sync.Once
	return func() { once.Do(m.wg.Done) }
}

// SwitchWorkspace переключает воркспейс на newPath:
// отмена фоновых задач → ожидание завершения (таймаут 5с) → перепривязка
// сервисов → обновление состояния и уведомление слушателей.
// Повторное переключение на текущий каталог — no-op.
func (m *WorkspaceManager) SwitchWorkspace(newPath string) error {
	newPath = strings.TrimSpace(newPath)
	if newPath == "" {
		return errors.New("workspace: пустой путь")
	}
	abs, err := filepath.Abs(newPath)
	if err != nil {
		return fmt.Errorf("workspace: разбор пути %q: %w", newPath, err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("workspace: директория %q не существует", abs)
		}
		return fmt.Errorf("workspace: доступ к %q: %w", abs, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("workspace: %q — не директория", abs)
	}

	m.mu.Lock()
	old := m.dir
	if old == abs {
		m.mu.Unlock()
		return nil // воркспейс уже активен
	}

	// 1. Отмена фоновых задач текущего поколения (сборки, сессии агента).
	m.cancelGen()

	// 2. Ожидание завершения отслеживаемых операций с таймаутом.
	//    Wait вынесен в горутину: mu удерживается, но Track, вызванный
	//    новым запуском, просто подождёт освобождения — дедлока нет.
	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(done)
	}()
	timedOut := false
	select {
	case <-done:
	case <-time.After(m.waitTimeout):
		timedOut = true
	}

	// 3. Перепривязка инстансов сервисов к newPath. StageManager и TaskService
	//    ссылаются на те же хранилища и следуют за перепривязкой.
	storeDir := filepath.Join(abs, storage.DefaultDir)
	if m.deps.Git != nil {
		m.deps.Git.SetPath(abs)
	}
	if m.deps.Artifacts != nil {
		m.deps.Artifacts.SetDir(storeDir)
	}
	if m.deps.TaskStore != nil {
		m.deps.TaskStore.SetDir(storeDir)
	}

	// 4. Обновление состояния и новое поколение контекста.
	m.dir = abs
	m.genCtx, m.cancelGen = context.WithCancel(context.Background())
	listeners := append([]switchListener(nil), m.listeners...)
	m.mu.Unlock()

	if timedOut {
		m.log.Warn("workspace: фоновые операции не завершились за таймаут — переключение принудительное",
			"timeout", m.waitTimeout, "from", old, "to", abs)
	}
	for _, fn := range listeners {
		fn(old, abs)
	}
	m.log.Info("workspace: контекст переключён", "from", old, "to", abs, "waited_out", timedOut)
	return nil
}
