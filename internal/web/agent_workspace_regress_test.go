// Регрессии изоляции workspace: сценарии, в которых терялись изменения
// пользователя или работа агента.
package web

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/git"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

func wsFile(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
}

func wsRead(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(data)
}

func wsAgentWrites() *scriptAgentLLM {
	return &scriptAgentLLM{responses: []*llm.Response{
		wsWriteResponse("agent.txt", "agent work"),
		{Content: "готово"},
	}}
}

// .workplace/ в .gitignore: изоляция работает, работа агента не теряется.
func TestWorkspaceIgnoredWorkplaceDir(t *testing.T) {
	for name, dirty := range map[string]bool{"чистое дерево": false, "есть изменения": true} {
		t.Run(name, func(t *testing.T) {
			e := newWSEnv(t, wsAgentWrites())
			wsFile(t, filepath.Join(e.dir, ".gitignore"), ".workplace/\n")
			require.NoError(t, e.git.Commit("ignore", []string{".gitignore"}))
			wsFile(t, filepath.Join(e.dir, ".workplace", "llm.json"), "{}")
			if dirty {
				e.userChanges(t)
			}

			id := startAgentSession(t, e.ts, "создай agent.txt")
			snap := waitForSessionStatus(t, e.ts, id, "completed")
			require.Equal(t, true, snap["requires_review"])
			require.NoError(t, e.svc.AcceptWorkspace(id))

			assert.Equal(t, "agent work", wsRead(t, filepath.Join(e.dir, "agent.txt")))
			assert.Empty(t, wsGitOut(t, e.dir, "stash", "list"))
			if dirty {
				e.assertUserRestored(t)
			}
		})
	}
}

// Незакоммиченные правки артефактов в .workplace переживают откат.
func TestWorkspaceRollbackKeepsTrackedArtifacts(t *testing.T) {
	e := newWSEnv(t, errorLLM{})
	epic := filepath.Join(e.dir, ".workplace", "epic.md")
	wsFile(t, epic, "v1")
	require.NoError(t, e.git.Commit("epic", []string{".workplace/epic.md"}))
	wsFile(t, epic, "правка пользователя")
	wsGitOut(t, e.dir, "add", ".workplace/epic.md")

	id := startAgentSession(t, e.ts, "упади")
	waitForSessionStatus(t, e.ts, id, "failed")

	assert.Equal(t, "правка пользователя", wsRead(t, epic))
}

// Проект в подкаталоге: правки вне него тоже сохраняются.
func TestWorkspaceSubdirProjectKeepsOutsideChanges(t *testing.T) {
	e := newWSEnv(t, errorLLM{})
	sub := filepath.Join(e.dir, "sub")
	wsFile(t, filepath.Join(sub, "s.txt"), "s")
	require.NoError(t, e.git.Commit("sub", []string{"sub/s.txt"}))
	e.svc.SetWorkDir(sub)
	e.svc.SetGitManager(git.NewGitManager(sub))
	e.userChanges(t)

	id := startAgentSession(t, e.ts, "упади")
	waitForSessionStatus(t, e.ts, id, "failed")

	e.assertUserRestored(t)
}

// Detached HEAD: пользователь не должен остаться на агентской ветке.
func TestWorkspaceDetachedHead(t *testing.T) {
	e := newWSEnv(t, wsAgentWrites())
	wsGitOut(t, e.dir, "checkout", "-q", "--detach")

	id := startAgentSession(t, e.ts, "создай agent.txt")
	waitForSessionStatus(t, e.ts, id, "completed")

	branch, err := e.git.GetCurrentBranch()
	require.NoError(t, err)
	assert.Equal(t, "HEAD", branch)
}

// Запуск без изменений: stash возвращается сразу, ревью не требуется.
func TestWorkspaceNoChangesRestoresImmediately(t *testing.T) {
	e := newWSEnv(t, &scriptAgentLLM{responses: []*llm.Response{{Content: "это ответ"}}})
	e.userChanges(t)

	id := startAgentSession(t, e.ts, "объясни код")
	snap := waitForSessionStatus(t, e.ts, id, "completed")

	assert.Equal(t, false, snap["requires_review"])
	e.assertUserRestored(t)
}
