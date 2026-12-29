// ollama_manager_test.go — тесты OllamaManager без настоящего ollama:
// роль движка играет сам тест-бинарник (os.Executable) в fake-режиме.
// Окружение WORKPLACE_TEST_FAKE_OLLAMA наследуется субпроцессом через
// os.Environ(), а TestMain перехватывает его до парсинга флагов testing —
// поэтому схема работает на Windows/macOS/Linux без shell-скриптов.
package desktop

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeOllamaEnv — маркер fake-режима тест-бинарника.
const fakeOllamaEnv = "WORKPLACE_TEST_FAKE_OLLAMA"

// TestMain — в обычном прогоне запускает тесты; в дочернем процессе (маркер
// в окружении) превращается в фейковый `ollama serve` и не возвращается,
// пока его не пошлют сигнал или не убьют.
func TestMain(m *testing.M) {
	switch os.Getenv(fakeOllamaEnv) {
	case "serve":
		fakeOllamaServe() // живёт до сигнала/kill
	case "exit":
		os.Exit(0) // умирает до готовности — fail-fast путь в Start
	case "silent":
		time.Sleep(time.Hour) // жив, но без HTTP — путь отмены ctx
	}
	os.Exit(m.Run())
}

// fakeOllamaServe — имитация `ollama serve`: HTTP API с /api/version, который
// отдаёт полученные окружением OLLAMA_MODELS и OLLAMA_HOST (тест проверяет,
// что менеджер их действительно передал), и graceful shutdown по SIGINT.
func fakeOllamaServe() {
	host := os.Getenv("OLLAMA_HOST")
	if host == "" {
		host = DefaultOllamaHost
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/version", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"version":"fake","models":%q,"host":%q}`,
			os.Getenv("OLLAMA_MODELS"), host)
	})

	srv := &http.Server{Addr: host, Handler: mux}
	go func() { _ = srv.ListenAndServe() }()

	// Graceful-путь Stop на Unix: SIGINT. На Windows менеджер бьёт Kill'ом —
	// его обрабатывать не нужно.
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt)
	<-sig

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
}

// freeHost — резервирует эфемерный порт loopback и отпускает его: субпроцесс
// займёт тот же адрес (кроме редкого гонки с чужим bind'ом).
func freeHost(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	host := ln.Addr().String()
	require.NoError(t, ln.Close())
	return host
}

// ollamaLog — коллектор логов [OLLAMA]: Logf вызывается из горутин-памперов,
// поэтому под мьютексом.
type ollamaLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *ollamaLog) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *ollamaLog) contains(substr string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, s := range l.lines {
		if strings.Contains(s, substr) {
			return true
		}
	}
	return false
}

// newFakeOllamaManager — менеджер с тест-бинарником в роли ollama и коллектором
// логов. Маркер режима ставится через t.Setenv: субпроцесс наследует его из
// os.Environ() внутри Start.
func newFakeOllamaManager(t *testing.T, mode string) (*OllamaManager, *ollamaLog) {
	t.Helper()
	bin, err := os.Executable()
	require.NoError(t, err)

	logs := &ollamaLog{}
	mgr := NewOllamaManager(OllamaOptions{
		BinaryPath:   bin,
		Host:         freeHost(t),
		ReadyTimeout: 10 * time.Second,
		Logf:         logs.logf,
	})
	t.Setenv(fakeOllamaEnv, mode)
	return mgr, logs
}

// TestOllamaStartStop — основной сценарий: старт, готовность API, изоляция
// окружения (OLLAMA_HOST/OLLAMA_MODELS дошли до процесса), Stop и повторный Stop.
func TestOllamaStartStop(t *testing.T) {
	mgr, logs := newFakeOllamaManager(t, "serve")
	workDir := t.TempDir()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	require.NoError(t, mgr.Start(ctx, workDir))
	t.Cleanup(func() { _ = mgr.Stop() })

	// Каталог моделей создан и виден менеджеру.
	modelsDir := filepath.Join(workDir, ".workplace", "ollama_models")
	fi, err := os.Stat(modelsDir)
	require.NoError(t, err)
	assert.True(t, fi.IsDir())
	assert.Equal(t, modelsDir, mgr.ModelsDir())
	assert.True(t, mgr.Running())

	// Движок получил OLLAMA_HOST и OLLAMA_MODELS.
	resp, err := http.Get(mgr.BaseURL() + "/api/version")
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	var v struct {
		Version string `json:"version"`
		Models  string `json:"models"`
		Host    string `json:"host"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&v))
	assert.Equal(t, modelsDir, v.Models, "OLLAMA_MODELS не дошёл до процесса")
	assert.Equal(t, strings.TrimPrefix(mgr.BaseURL(), "http://"), v.Host,
		"OLLAMA_HOST не дошёл до процесса")

	// Stop: процесс завершён, состояние сброшено.
	require.NoError(t, mgr.Stop())
	assert.False(t, mgr.Running())
	assert.True(t, logs.contains("запущен"), "лог старта потерян: %v", logs.lines)
	assert.True(t, logs.contains("остановлен"))

	// Повторный Stop — no-op.
	require.NoError(t, mgr.Stop())
}

// TestOllamaStartTwice — второй Start на живом менеджере: ErrOllamaRunning,
// второй процесс не поднимается.
func TestOllamaStartTwice(t *testing.T) {
	mgr, _ := newFakeOllamaManager(t, "serve")
	workDir := t.TempDir()
	ctx := context.Background()

	require.NoError(t, mgr.Start(ctx, workDir))
	t.Cleanup(func() { _ = mgr.Stop() })

	assert.ErrorIs(t, mgr.Start(ctx, workDir), ErrOllamaRunning)
}

// TestOllamaStopWithoutStart — Stop/Running у свежего менеджера: no-op с nil,
// пустой workDir отбивается до побочных эффектов.
func TestOllamaStopWithoutStart(t *testing.T) {
	mgr := NewOllamaManager(OllamaOptions{})

	assert.False(t, mgr.Running())
	require.NoError(t, mgr.Stop())
	assert.ErrorContains(t, mgr.Start(context.Background(), ""), "workDir")
}

// TestOllamaDiesBeforeReady — процесс умирает во время старта: Start падает
// сразу (не выжидая ReadyTimeout), сбрасывает состояние и остаётся пригодным
// к повторному запуску.
func TestOllamaDiesBeforeReady(t *testing.T) {
	mgr, _ := newFakeOllamaManager(t, "exit")

	started := time.Now()
	err := mgr.Start(context.Background(), t.TempDir()) // ReadyTimeout = 10s
	require.Error(t, err)
	assert.Less(t, time.Since(started), 5*time.Second,
		"fail-fast не сработал: ждали весь ReadyTimeout")
	assert.False(t, mgr.Running(), "состояние должно быть сброшено после abortStart")

	// Менеджер переиспользуем: тот же экземпляр стартует уже в режиме serve.
	t.Setenv(fakeOllamaEnv, "serve")
	require.NoError(t, mgr.Start(context.Background(), t.TempDir()))
	assert.True(t, mgr.Running())
	require.NoError(t, mgr.Stop())
}

// TestOllamaCancelWhileWaiting — отмена ctx во время polling прерывает Start,
// процесс не остаётся сиротой.
func TestOllamaCancelWhileWaiting(t *testing.T) {
	mgr, _ := newFakeOllamaManager(t, "silent") // жив, но без HTTP

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()

	err := mgr.Start(ctx, t.TempDir())
	require.ErrorContains(t, err, "отменено")
	assert.False(t, mgr.Running(), "процесс должен быть убит и состояние сброшено")
}

// TestOllamaResolveBinary — приоритет явного BinaryPath над fallback'ом
// .workplace/bin и ошибка со списком проверенных путей.
func TestOllamaResolveBinary(t *testing.T) {
	dir := t.TempDir()

	// Fallback: файл в .workplace/bin существует — найден без явного пути.
	fallback := filepath.Join(dir, ".workplace", "bin", ollamaExeName())
	require.NoError(t, os.MkdirAll(filepath.Dir(fallback), 0o755))
	require.NoError(t, os.WriteFile(fallback, []byte("#!/bin/sh\n"), 0o755))

	got, err := NewOllamaManager(OllamaOptions{}).resolveBinary(dir)
	require.NoError(t, err)
	assert.Equal(t, fallback, got)

	// Явный путь приоритетнее fallback'а.
	explicit := filepath.Join(dir, "custom-ollama")
	require.NoError(t, os.WriteFile(explicit, []byte("#!/bin/sh\n"), 0o755))
	got, err = NewOllamaManager(OllamaOptions{BinaryPath: explicit}).resolveBinary(dir)
	require.NoError(t, err)
	assert.Equal(t, explicit, got)

	// Ничего нет — ошибка со списком проверенных путей.
	_, err = NewOllamaManager(OllamaOptions{
		BinaryPath: filepath.Join(dir, "nope"),
	}).resolveBinary(t.TempDir())
	assert.ErrorContains(t, err, "не найден")
}
