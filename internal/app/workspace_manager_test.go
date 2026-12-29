// Юнит-тесты менеджера воркспейсов: перепривязка сервисов, отмена
// фоновых операций, таймаут ожидания, валидация пути, отсутствие утечек
// горутин при многократных переключениях.
package app

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/git"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/storage"
)

func absW(t *testing.T, p string) string {
	t.Helper()
	a, err := filepath.Abs(p)
	require.NoError(t, err)
	return a
}

type wsEnv struct {
	wm        *WorkspaceManager
	gm        *git.GitManager
	artifacts *storage.FileStore
	tasks     *storage.TaskStore
	dirA      string
	dirB      string
}

func newWSEnv(t *testing.T) *wsEnv {
	t.Helper()
	dirA, dirB := absW(t, t.TempDir()), absW(t, t.TempDir())
	gm := git.NewGitManager(dirA)
	artifacts := storage.NewFileStore(filepath.Join(dirA, storage.DefaultDir))
	tasks := storage.NewTaskStore(filepath.Join(dirA, storage.DefaultDir))
	wm := NewWorkspaceManager(dirA, WorkspaceDeps{Git: gm, Artifacts: artifacts, TaskStore: tasks})
	return &wsEnv{wm: wm, gm: gm, artifacts: artifacts, tasks: tasks, dirA: dirA, dirB: dirB}
}

// Перепривязка сервисов и уведомление слушателей.
func TestWorkspaceSwitchRebindsServices(t *testing.T) {
	e := newWSEnv(t)
	var events [][2]string
	e.wm.OnSwitch(func(oldDir, newDir string) {
		events = append(events, [2]string{oldDir, newDir})
	})

	require.NoError(t, e.wm.SwitchWorkspace(e.dirB))

	assert.Equal(t, e.dirB, e.wm.Dir())
	assert.Equal(t, e.dirB, e.gm.Path(), "git-менеджер перепривязан")
	assert.Equal(t, filepath.Join(e.dirB, storage.DefaultDir), e.artifacts.Dir())
	assert.Equal(t, filepath.Join(e.dirB, storage.DefaultDir), e.tasks.Dir())

	require.Len(t, events, 1)
	assert.Equal(t, [2]string{e.dirA, e.dirB}, events[0])

	// Обратное переключение — слушатель вызван второй раз.
	require.NoError(t, e.wm.SwitchWorkspace(e.dirA))
	require.Len(t, events, 2)
	assert.Equal(t, [2]string{e.dirB, e.dirA}, events[1])
}

// Фоновая операция, производная от BackgroundContext, отменяется при
// переключении (context canceled).
func TestWorkspaceSwitchCancelsTrackedOperations(t *testing.T) {
	e := newWSEnv(t)
	ctx := e.wm.BackgroundContext()

	finished := make(chan struct{})
	var cancelErr error
	doneFn := e.wm.Track()
	go func() {
		defer close(finished)
		defer doneFn()
		select {
		case <-ctx.Done():
			cancelErr = ctx.Err()
		case <-time.After(5 * time.Second):
			t.Error("фоновая операция не отменена переключением")
		}
	}()

	require.NoError(t, e.wm.SwitchWorkspace(e.dirB))

	select {
	case <-finished:
	case <-time.After(2 * time.Second):
		t.Fatal("Track не разблокировал SwitchWorkspace")
	}
	assert.ErrorIs(t, cancelErr, context.Canceled)

	// Новое поколение контекста живо (не отменено).
	assert.NoError(t, e.wm.BackgroundContext().Err())
}

// Просрочившаяся операция не блокирует переключение навсегда: SwitchWorkspace
// возвращается по таймауту ожидания.
func TestWorkspaceSwitchWaitTimeout(t *testing.T) {
	e := newWSEnv(t)
	e.wm.SetWaitTimeout(50 * time.Millisecond)

	doneFn := e.wm.Track()
	go func() {
		time.Sleep(400 * time.Millisecond) // игнорирует контекст — «залипшая» операция
		doneFn()
	}()

	start := time.Now()
	require.NoError(t, e.wm.SwitchWorkspace(e.dirB))
	elapsed := time.Since(start)

	assert.Less(t, elapsed, 300*time.Millisecond,
		"переключение должно вернуться по таймауту, а не ждать operation")
	assert.Equal(t, e.dirB, e.wm.Dir())
}

func TestWorkspaceSwitchValidation(t *testing.T) {
	e := newWSEnv(t)

	file := filepath.Join(t.TempDir(), "not-a-dir.txt")
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o644))

	cases := map[string]string{
		"пустой путь":        "",
		"пробелы":            "   ",
		"директория не найдена": filepath.Join(t.TempDir(), "нет-такого"),
		"не директория":      file,
	}
	for name, path := range cases {
		t.Run(name, func(t *testing.T) {
			err := e.wm.SwitchWorkspace(path)
			require.Error(t, err)
			// Состояние не испорчено ошибочным переключением.
			assert.Equal(t, e.dirA, e.wm.Dir())
			assert.NoError(t, e.wm.BackgroundContext().Err(), "поколение не отменено")
		})
	}
}

// Переключение на текущий каталог — no-op без уведомления слушателей.
func TestWorkspaceSwitchSameDirNoop(t *testing.T) {
	e := newWSEnv(t)
	calls := 0
	e.wm.OnSwitch(func(oldDir, newDir string) { calls++ })

	require.NoError(t, e.wm.SwitchWorkspace(e.dirA))
	assert.Zero(t, calls)
	assert.Equal(t, e.dirA, e.wm.Dir())
}

// Многократные переключения не оставляют горутин (критерий приемки: отсутствие
// утечек памяти/горутин; детальный heap-профиль — cmd/pprof, -debug-addr).
func TestWorkspaceSwitchNoGoroutineLeaks(t *testing.T) {
	e := newWSEnv(t)
	for i := range 5 { // прогрев: фоновые горутины тестового рантайма
		_ = i
	}
	time.Sleep(100 * time.Millisecond)
	baseline := runtime.NumGoroutine()

	for i := range 20 {
		dir := e.dirB
		if i%2 == 0 {
			dir = e.dirA
		}
		doneFn := e.wm.Track()
		go func() { doneFn() }()
		require.NoError(t, e.wm.SwitchWorkspace(dir))
	}
	time.Sleep(300 * time.Millisecond)

	after := runtime.NumGoroutine()
	assert.LessOrEqual(t, after, baseline+3,
		"после 20 переключений горутин не должно накапливаться (было %d, стало %d)", baseline, after)
}
