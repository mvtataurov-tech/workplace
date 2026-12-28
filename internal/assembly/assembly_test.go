package assembly

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/app"
	"github.com/mvtataurov-tech/workplace/internal/app/agent"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/git"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/shell"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/storage"
	"github.com/mvtataurov-tech/workplace/internal/web"
)

type writeOnce struct{ calls atomic.Int32 }

func (w *writeOnce) ChatWithTools(context.Context, []llm.Message, []llm.Tool, llm.ChatOptions) (*llm.Response, error) {
	if w.calls.Add(1) > 1 {
		return &llm.Response{Content: "готово"}, nil
	}
	return &llm.Response{ToolCalls: []llm.ToolCall{{
		ID: "1", Name: "file_write",
		Arguments: map[string]any{"path": "hello.txt", "content": "hi"},
	}}}, nil
}

// Агент приложения должен уметь писать файлы проекта.
func TestAgentCanWriteProjectFiles(t *testing.T) {
	dir := t.TempDir()
	g := git.NewGitManager(dir) // не репозиторий: изоляция выключена
	store := filepath.Join(dir, storage.DefaultDir)
	_, svc := ProjectsAndAgent(Deps{
		ProjectDir: dir, Git: g, Artifacts: storage.NewFileStore(store),
		Tasks: app.NewTaskService(storage.NewTaskStore(store), g),
		Shell: shell.NewShellRunner(),
	})
	// Один провайдер на запуск, а не на каждый вызов.
	provider := &writeOnce{}
	svc.SetLLMSource(func() agent.LLMProvider { return provider })
	_, err := svc.Run(web.AgentRunRequest{Task: "создай hello.txt"})
	require.NoError(t, err)

	require.Eventually(t, func() bool { return provider.calls.Load() > 1 }, 5*time.Second, 10*time.Millisecond)
	data, err := os.ReadFile(filepath.Join(dir, "hello.txt"))
	require.NoError(t, err)
	assert.Equal(t, "hi", string(data))
}
