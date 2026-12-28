package tools

import (
	"fmt"

	"github.com/mvtataurov-tech/workplace/internal/app/agent"
	"github.com/mvtataurov-tech/workplace/internal/app/agent/memory"
	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/shell"
)

// compile-time проверки: *shell.Runner удовлетворяет обоим интерфейсам.
var (
	_ StreamShellRunner = (*shell.Runner)(nil)
	_ ShellExecutor     = (*shell.Runner)(nil)
)

// AdvancedDeps — зависимости сборки продвинутых инструментов агента.
// Компоненты через узкие интерфейсы; nil-компонент означает, что его
// инструменты просто не включаются в набор.
type AdvancedDeps struct {
	RootDir string // корень проекта (рабочий каталог git и база для путей)

	Shell  StreamShellRunner // shell_exec (стриминг через StreamEx); *shell.Runner
	GitCLI ShellExecutor     // git_status/diff/log (Run); часто тот же *shell.Runner
	Git    GitCommitter      // git_commit; *git.GitManager

	Artifacts ArtifactStoreAPI // artifact_*; *storage.FileStore

	ContextBuilder ContextBuilderAPI // context_get; *app.ContextBuilder
	// StoryContext опционально переопределяет сборку контекста историй;
	// если пусто — берётся type assertion из ContextBuilder.
	StoryContext StoryContextBuilderAPI
	// ProjectMode — режим активного проекта (nil — production);
	// в режиме «Сталкер» context_get не требует stage/story-артефактов.
	ProjectMode func() domain.ProjectMode

	Tasks TaskServiceAPI // task_*; *app.TaskService

	MCP MCPCaller // mcp_call; *mcp.Gateway

	// LongTerm — долгосрочная память агента (memory_store/search/list/delete);
	// ShortTerm — краткосрочная память (memory_recall). nil → инструменты
	// соответствующего типа не включаются.
	LongTerm  memory.LongTermMemory
	ShortTerm *memory.ShortTermMemory

	AllowedCommands   []string // whitelist команд shell_exec (agent.allowed_commands)
	AllowedMCPServers []string // whitelist серверов mcp_call (agent.allowed_mcp_servers)
}

// NewAdvancedTools собирает набор продвинутых инструментов агента из
// доступных зависимостей. attempt_completion включается всегда (ядро
// обрабатывает его встроенно; RegisterAll пропускает зарезервированное имя).
func NewAdvancedTools(d AdvancedDeps) []agent.Tool {
	var out []agent.Tool
	add := func(t agent.Tool) {
		if t != nil {
			out = append(out, t)
		}
	}

	// shell_exec (AGENT-SHELL-01).
	if d.Shell != nil && d.GitCLI != nil {
		shellTool := NewShellExecTool(d.RootDir, d.Shell)
		shellTool.AllowedCommands = d.AllowedCommands
		add(shellTool)
	}

	// git_* (AGENT-GIT-01…04).
	if d.GitCLI != nil {
		add(NewGitStatusTool(d.RootDir, d.GitCLI))
		add(NewGitDiffTool(d.RootDir, d.GitCLI))
		add(NewGitLogTool(d.RootDir, d.GitCLI))
	}
	if d.Git != nil && d.GitCLI != nil {
		add(NewGitCommitTool(d.RootDir, d.GitCLI, d.Git))
	}

	// context_get (AGENT-CTX-01).
	if d.ContextBuilder != nil {
		builder := NewContextGetTool(d.ContextBuilder)
		if d.StoryContext != nil {
			builder.Stories = d.StoryContext
		} else if sb, ok := d.ContextBuilder.(StoryContextBuilderAPI); ok {
			builder.Stories = sb
		}
		builder.RootDir = d.RootDir
		builder.Mode = d.ProjectMode
		add(builder)
	}

	// artifact_* (AGENT-ART-01…03).
	if d.Artifacts != nil {
		add(NewArtifactListTool(d.Artifacts))
		add(NewArtifactReadTool(d.Artifacts))
		add(NewArtifactWriteTool(d.Artifacts))
	}

	// task_* (AGENT-TASK-01…03).
	if d.Tasks != nil {
		add(NewTaskTreeTool(d.Tasks))
		add(NewTaskCreateStoryTool(d.Tasks))
		add(NewTaskSyncTool(d.Tasks))
	}

	// mcp_call (AGENT-MCP-01).
	if d.MCP != nil {
		add(NewMCPCallTool(d.MCP, d.AllowedMCPServers))
	}

	// memory_* (AGENT-MEM-03).
	if d.LongTerm != nil || d.ShortTerm != nil {
		for _, t := range NewMemoryTools(d.LongTerm, d.ShortTerm) {
			add(t)
		}
	}

	// think и attempt_completion — без внешних зависимостей.
	add(NewThinkTool())
	add(NewAttemptCompletionTool())

	return out
}

// RegisterAll регистрирует инструменты в реестре агента. Зарезервированное
// имя attempt_completion пропускается: ядро интерпретирует его вызов
// встроенно (agent.AttemptCompletionTool). Возвращает первую ошибку
// регистрации с именем инструмента.
func RegisterAll(reg *agent.ToolRegistry, ts ...agent.Tool) error {
	for _, t := range ts {
		if t == nil {
			continue
		}
		if t.Name() == agent.AttemptCompletionTool {
			continue // reserved: обрабатывается ядром агента
		}
		if err := reg.Register(t); err != nil {
			return fmt.Errorf("tools: регистрация %q: %w", t.Name(), err)
		}
	}
	return nil
}
