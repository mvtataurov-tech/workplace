package tools

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/app/agent"
	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/git"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/shell"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/storage"
)

// --- SchemaFromStruct (AGENT-TOOLS-01) -----------------------------------------------------------

type sampleParams struct {
	Command string   `json:"command" jsonschema:"required,description=Shell-команда"`
	Workdir string   `json:"workdir,omitempty"`
	Timeout int      `json:"timeout,omitempty"`
	Ratio   float64  `json:"ratio,omitempty"`
	Verbose bool     `json:"verbose,omitempty"`
	Files   []string `json:"files,omitempty"`
	Skipped string   `json:"-"`
	hidden  string
}

func TestSchemaFromStruct(t *testing.T) {
	schema := SchemaFromStruct(sampleParams{})

	require.Equal(t, "object", schema.Type)
	require.Len(t, schema.Properties, 6) // Skipped и hidden пропущены

	cmd := schema.Properties["command"]
	require.NotNil(t, cmd)
	require.Equal(t, "string", cmd.Type)
	require.Equal(t, "Shell-команда", cmd.Description)

	require.Equal(t, "integer", schema.Properties["timeout"].Type)
	require.Equal(t, "number", schema.Properties["ratio"].Type)
	require.Equal(t, "boolean", schema.Properties["verbose"].Type)
	require.Equal(t, "array", schema.Properties["files"].Type)

	require.Equal(t, []string{"command"}, schema.Required)
}

// --- TestToolConversion_ToOpenAIFormat (AGENT-TOOLS-01) ---------------------------------------------

func TestToolConversion_ToOpenAIFormat(t *testing.T) {
	dir := t.TempDir()
	runner := &fakeRunner{result: &shell.ShellResult{}}
	committer := &fakeCommitter{}
	store := storage.NewFileStore(t.TempDir())
	tasks := &fakeTasks{tree: &domain.TaskTree{EpicID: "epic_001"}}
	caller := &fakeMCPCaller{}

	toolset := NewAdvancedTools(AdvancedDeps{
		RootDir:           dir,
		Shell:             runner,
		GitCLI:            runner,
		Git:               committer,
		Artifacts:         store,
		ContextBuilder:    &fakeContextBuilder{},
		Tasks:             tasks,
		MCP:               caller,
		AllowedCommands:   []string{"ls", "git"},
		AllowedMCPServers: []string{"gateway"},
	})

	// 15 инструментов, включая attempt_completion.
	require.Len(t, toolset, 15)

	reg := agent.NewToolRegistry()
	require.NoError(t, RegisterAll(reg, toolset...))
	// attempt_completion зарезервирован ядром — в реестре 14.
	require.Equal(t, 14, reg.Len())

	oaTools := reg.ToOpenAITools()
	byName := map[string]agent.Tool{}
	for _, tool := range toolset {
		if tool.Name() != agent.AttemptCompletionTool {
			byName[tool.Name()] = tool
		}
	}

	oaiByName := make(map[string]bool, len(oaTools))
	for _, ot := range oaTools {
		oaiByName[ot.Name] = true
		require.NotEmpty(t, ot.Description)
		require.Equal(t, "object", ot.Parameters["type"])
	}

	// Все инструменты реестра сконвертированы.
	require.Len(t, oaTools, 14)
	for name := range byName {
		require.True(t, oaiByName[name], "инструмент %q отсутствует в OpenAI tools", name)
	}

	// Required-поля доходят до схемы.
	shellTool := byName["shell_exec"]
	require.NotNil(t, shellTool)
	require.ElementsMatch(t, []string{"command"}, shellTool.Parameters()["required"])

	commitTool := byName["git_commit"]
	require.NotNil(t, commitTool)
	require.ElementsMatch(t, []string{"message"}, commitTool.Parameters()["required"])

	writeTool := byName["artifact_write"]
	require.NotNil(t, writeTool)
	require.ElementsMatch(t, []string{"type", "title", "content"}, writeTool.Parameters()["required"])

	createStoryTool := byName["task_create_story"]
	require.NotNil(t, createStoryTool)
	require.ElementsMatch(t, []string{"feature_id", "title"}, createStoryTool.Parameters()["required"])

	mcpTool := byName["mcp_call"]
	require.NotNil(t, mcpTool)
	require.ElementsMatch(t, []string{"server", "tool"}, mcpTool.Parameters()["required"])
}

// --- compile-time проверки интерфейсов ---------------------------------------------------------------

var (
	_ StreamShellRunner = (*shell.Runner)(nil)
	_ GitCommitter      = (*git.GitManager)(nil)
	_ agent.Tool        = (*LoggingTool)(nil)
)
