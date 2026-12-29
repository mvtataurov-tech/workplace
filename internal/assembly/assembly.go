// Package assembly собирает части приложения, общие для веб- и десктопной
// версий, чтобы их возможности не расходились.
package assembly

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/mvtataurov-tech/workplace/internal/app"
	"github.com/mvtataurov-tech/workplace/internal/app/agent"
	"github.com/mvtataurov-tech/workplace/internal/app/agent/tools"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/git"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/shell"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/storage"
	"github.com/mvtataurov-tech/workplace/internal/web"
)

// Deps — инфраструктура проекта, уже созданная точкой входа.
type Deps struct {
	ProjectDir string
	Project    *llm.Project // nil допустим
	Git        *git.GitManager
	Artifacts  *storage.FileStore
	Tasks      *app.TaskService
	Shell      *shell.Runner
	// Workspace — менеджер воркспейсов (nil — переключение на лету
	// выключено): файловые инструменты агента регистрируются для перепривязки
	// корня при переключении проекта.
	Workspace *app.WorkspaceManager
	// Ctx — корневой сигнальный контекст приложения (SIGINT/SIGTERM из
	// точки входа): передаётся сервису агента, чтобы при остановке активные
	// сессии и их shell-процессы получали отмену и не выживали после
	// завершения сервера (nil — context.Background()).
	Ctx context.Context
}

// ProjectsAndAgent создаёт менеджер проектов и сервис AI-агента. Провайдер
// LLM агенту задаётся после создания сервера: SetLLMSource(srv.AgentProvider).
func ProjectsAndAgent(d Deps) (*app.ProjectManager, *web.AgentService) {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	storeDir := filepath.Join(d.ProjectDir, storage.DefaultDir)

	// CRUD в .workplace/projects.json; select переключает рабочие директории
	// ContextBuilder и CodeGenerator на репозиторий активного проекта.
	projects := app.NewProjectManager(storage.NewProjectStore(storeDir))
	projects.SetLogger(log)
	builder := app.NewContextBuilder(d.Artifacts)
	var client *llm.LLMClient
	if d.Project != nil {
		client, _ = d.Project.NewClient(llm.Config{}) // ошибка config.yaml не мешает созданию клиента
	} else {
		client = llm.NewLLMClient(llm.Config{})
	}
	projects.SetContextBuilder(builder)
	projects.SetCodeGenerator(app.NewCodeGenerator(client, d.Artifacts, d.Git))
	if err := projects.RestoreActive(); err != nil {
		fmt.Fprintf(os.Stderr, "предупреждение: проекты: %v\n", err)
	}

	// Конфигурация агента — секция agent в .workplace/config.yaml (необязательна).
	cfg, err := agent.LoadAgentConfig(filepath.Join(d.ProjectDir, llm.DefaultProjectConfigPath))
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			fmt.Fprintf(os.Stderr, "предупреждение: конфигурация агента: %v\n", err)
		}
		cfg = &agent.AgentConfig{}
	}
	registry := agent.NewToolRegistry()
	// Файловые инструменты не входят в NewAdvancedTools. Инстансы сохраняются:
	// при переключении воркспейса их корень перепривязывается (RebindDir).
	fileRead := tools.NewFileReadTool(d.ProjectDir)
	fileWrite := tools.NewFileWriteTool(d.ProjectDir)
	fileList := tools.NewFileListTool(d.ProjectDir)
	fileSearch := tools.NewFileSearchTool(d.ProjectDir, d.Shell)
	if err := tools.RegisterAll(registry,
		fileRead, fileWrite, fileList, fileSearch,
	); err != nil {
		fmt.Fprintf(os.Stderr, "предупреждение: инструменты агента: %v\n", err)
	}
	if err := tools.RegisterAll(registry, tools.NewAdvancedTools(tools.AdvancedDeps{
		RootDir:        d.ProjectDir,
		Shell:          d.Shell,
		GitCLI:         d.Shell,
		Git:            d.Git,
		Artifacts:      d.Artifacts,
		ContextBuilder: builder,
		Tasks:          d.Tasks,
		ProjectMode:    projects.ActiveMode,
	})...); err != nil {
		fmt.Fprintf(os.Stderr, "предупреждение: инструменты агента: %v\n", err)
	}
	svc := web.NewAgentService(client, registry, *cfg)
	svc.SetWorkDir(d.ProjectDir)
	svc.SetProjectModeProvider(projects.ActiveMode)
	svc.SetLogger(log)
	// Изоляция workspace: stash изменений пользователя + ветка agent/wip-*.
	svc.SetGitManager(d.Git)
	// Менеджер воркспейсов: поколенческий контекст сессий, ожидание при
	// переключении и перепривязка корней файловых инструментов.
	if d.Workspace != nil {
		svc.SetWorkspace(d.Workspace)
		for _, t := range []tools.RootSetter{fileRead, fileWrite, fileList, fileSearch} {
			svc.RegisterFileTool(t)
		}
	}
	// Сквозной сигнальный контекст: SIGINT/SIGTERM отменяет корневой контекст
	// точки входа, и активные сессии агента (горутины ReAct-цикла и shell-
	// процессы внутри инструментов) получают отмену при остановке — см.
	// cmd/workplace-desktop/main.go.
	if d.Ctx != nil {
		svc.SetRootContext(d.Ctx)
	}
	return projects, svc
}
