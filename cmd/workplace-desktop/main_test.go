// Приёмочная проверка сквозного сигнального контекста (graceful shutdown).
//
// main() создаёт корневой контекст через signal.NotifyContext(os.Interrupt,
// SIGTERM) и передаёт его всем долгоживущим сервисам: shell-runner
// (shell.WithBaseContext), AI-агент (assembly.ProjectsAndAgent → Deps.Ctx →
// AgentService.SetRootContext), desktop.App (Options.ReqCtx) и провижининг
// Ollama. Тест воспроизводит ту же сборку на изолированном каталоге проекта,
// имитирует настоящую отправку сигнала ОС (сигнал самому себе) и проверяет,
// что в течение shutdownTimeout (desktop.DefaultShutdownTimeout — 5 секунд):
//
//   - shell-команда, запущенная с context.Background(), убита: процесс
//     завершился с context.Canceled;
//   - активная сессия агента отменена и её горутина завершилась.
//
// На Windows портативной отправки сигнала себе нет (см.
// signal_windows_test.go) — тест пропускается.
package main

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/mvtataurov-tech/workplace/internal/app"
	"github.com/mvtataurov-tech/workplace/internal/app/agent"
	"github.com/mvtataurov-tech/workplace/internal/assembly"
	"github.com/mvtataurov-tech/workplace/internal/desktop"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/git"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/shell"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/storage"
	"github.com/mvtataurov-tech/workplace/internal/web"
)

// shutdownTimeout — тот же grace-период, с которым при остановке гасятся
// фоновые задачи (desktop.DefaultShutdownTimeout).
const shutdownTimeout = desktop.DefaultShutdownTimeout

// blockingLLM — LLM-провайдер, чей ChatWithTools блокируется до отмены
// контекста: имитирует долгий запрос модели внутри ReAct-цикла (активную
// горутину агента, которую должен отменить сигнальный контекст).
type blockingLLM struct {
	started chan struct{}
	once    sync.Once
}

func (f *blockingLLM) ChatWithTools(ctx context.Context, _ []llm.Message, _ []llm.Tool,
	_ llm.ChatOptions) (*llm.Response, error) {
	f.once.Do(func() { close(f.started) })
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestMain_GracefulShutdown_CancelsBackgroundTasks(t *testing.T) {
	if !selfSignalSupported {
		t.Skip("отправка сигнала себе не реализована для этой ОС")
	}

	// Та же обвязка, что в main(): корневой контекст из signal.NotifyContext.
	rootCtx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

	projectDir := t.TempDir()
	storeDir := projectDir + string(os.PathSeparator) + storage.DefaultDir
	gitMgr := git.NewGitManager(projectDir)

	// 1. Shell-runner: долгая команда, запущенная с context.Background()
	// (сценарий «фоновый сервис забыл контекст запроса» — как у агента и
	// планировщика до introduction WithBaseContext).
	runner := shell.NewShellRunner(shell.WithBaseContext(rootCtx))
	shellDone := make(chan error, 1)
	go func() {
		_, err := runner.Run(context.Background(), "sleep 60", "")
		shellDone <- err
	}()

	// 2. AI-агент — та же сборка, что в main(): assembly.ProjectsAndAgent
	// получает корневой сигнальный контекст через Deps.Ctx; LLM подменяется
	// блокирующей заглушкой через SetLLMSource.
	fakeLLM := &blockingLLM{started: make(chan struct{})}
	_, agentSvc := assembly.ProjectsAndAgent(assembly.Deps{
		ProjectDir: projectDir,
		Git:        gitMgr,
		Artifacts:  storage.NewFileStore(storeDir),
		Tasks:      app.NewTaskService(storage.NewTaskStore(storeDir), gitMgr),
		Shell:      runner,
		Ctx:        rootCtx,
	})
	agentSvc.SetLLMSource(func() agent.LLMProvider { return fakeLLM })

	// ID сессии — дельтой List до и после запуска (webAgentSession —
	// внутренний тип пакета web, поля unexported).
	before := map[string]bool{}
	for _, s := range agentSvc.List() {
		before[s.ID] = true
	}
	if _, err := agentSvc.Run(web.AgentRunRequest{Task: "долгая задача"}); err != nil {
		t.Fatalf("агент: запуск сессии: %v", err)
	}
	select {
	case <-fakeLLM.started:
	case <-time.After(shutdownTimeout):
		t.Fatal("агент: LLM не вызывался за shutdownTimeout — сессия не стартовала")
	}
	sessionID := ""
	for _, s := range agentSvc.List() {
		if !before[s.ID] {
			sessionID = s.ID
			break
		}
	}
	if sessionID == "" {
		t.Fatal("агент: новая сессия не появилась в List")
	}

	// 3. Имитация сигнала ОС: SIGTERM самому себе — ровно как при остановке
	// приложения (Ctrl+C / kill). Handler установил NotifyContext выше.
	if err := sendSelfSignal(syscall.SIGTERM); err != nil {
		t.Fatalf("сигнал себе: %v", err)
	}

	// 4. Критерии приёмки: shell-процесс и горутина агента завершаются
	// в течение shutdownTimeout.
	select {
	case err := <-shellDone:
		if err == nil {
			t.Error("shell: `sleep 60` завершился штатно — ожидалась отмена контекста")
		} else if !errors.Is(err, context.Canceled) {
			t.Errorf("shell: ожидался context.Canceled, получено: %v", err)
		}
	case <-time.After(shutdownTimeout):
		t.Error("shell-runner: процесс не убит за shutdownTimeout — утечка после остановки сервера")
	}

	deadline := time.NewTimer(shutdownTimeout)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	status := agent.SessionStatusRunning
loop:
	for {
		for _, s := range agentSvc.List() {
			if s.ID == sessionID && s.Status != agent.SessionStatusRunning {
				status = s.Status
				break loop
			}
		}
		select {
		case <-deadline.C:
			break loop
		case <-tick.C:
		}
	}
	if status == agent.SessionStatusRunning {
		t.Error("агент: сессия не завершилась за shutdownTimeout — утечка горутины после остановки сервера")
	} else if status != agent.SessionStatusCancelled {
		t.Errorf("агент: сессия: ожидался статус %q, получен %q",
			agent.SessionStatusCancelled, status)
	}
}
