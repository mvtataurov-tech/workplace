package agent

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// TestAgentSessions_SaveAndLoad — AGENT-UI-08: сохранение и загрузка сессий.
func TestAgentSessions_SaveAndLoad(t *testing.T) {
	dir := t.TempDir()
	store := NewSessionStore(dir)

	require.Equal(t, filepath.Join(dir, ".workplace", "agent-sessions"), store.Dir())

	now := time.Now().UTC()
	sess := &UISession{
		ID:         "0123456789abcdef0123456789abcdef",
		Task:       "исправить баг в парсере",
		StartedAt:  now.Add(-time.Minute),
		Status:     SessionStatusCompleted,
		Iterations: 7,
		TokensUsed: 12345,
		Messages:   []llm.Message{{Role: "user", Content: "задача"}},
		Result: &SessionResult{
			FinalAnswer:  "готово",
			FilesChanged: []string{"parser.go"},
			Iterations:   7,
			TokensUsed:   12345,
			DurationMS:   61000,
		},
	}

	require.NoError(t, store.Save(sess))

	// Файт лежит в .workplace/agent-sessions/{id}.json.
	path := filepath.Join(dir, ".workplace", "agent-sessions", sess.ID+".json")
	loaded, err := store.Get(sess.ID)
	require.NoError(t, err)
	assert.Equal(t, sess.ID, loaded.ID)
	assert.Equal(t, sess.Task, loaded.Task)
	assert.Equal(t, SessionStatusCompleted, loaded.Status)
	assert.Equal(t, 7, loaded.Iterations)
	assert.Equal(t, 12345, loaded.TokensUsed)
	require.NotNil(t, loaded.Result)
	assert.Equal(t, "готово", loaded.Result.FinalAnswer)
	require.Len(t, loaded.Messages, 1)

	// Файт действительно на диске.
	data, err := readFileForConfig(path)
	require.NoError(t, err)
	assert.Contains(t, string(data), "исправить баг")
}

func TestAgentSessions_ListSortedAndLimited(t *testing.T) {
	dir := t.TempDir()
	store := NewSessionStore(dir)
	base := time.Now().UTC()

	for i, id := range []string{
		"aaaaaaaa00000001",
		"bbbbbbbb00000002",
		"cccccccc00000003",
	} {
		sess := &UISession{
			ID:        id,
			Task:      "задача " + id[:4],
			StartedAt: base.Add(time.Duration(i) * time.Minute),
			Status:    SessionStatusCompleted,
		}
		require.NoError(t, store.Save(sess))
	}

	// Битый файл пропускается.
	badDir := filepath.Join(dir, ".workplace", "agent-sessions")
	require.NoError(t, writeFileForTest(filepath.Join(badDir, "dddddddd00000004.json"), []byte("{не json")))

	all, err := store.List(0)
	require.NoError(t, err)
	require.Len(t, all, 3)
	// Новые сверху.
	assert.Equal(t, "cccccccc00000003", all[0].ID)
	assert.Equal(t, "aaaaaaaa00000001", all[2].ID)

	limited, err := store.List(2)
	require.NoError(t, err)
	require.Len(t, limited, 2)
}

func TestAgentSessions_InvalidIDs(t *testing.T) {
	dir := t.TempDir()
	store := NewSessionStore(dir)

	// Path traversal и короткий ID.
	_, err := store.Get("../etc/passwd")
	assert.Error(t, err)
	_, err = store.Get("short")
	assert.Error(t, err)
	_, err = store.Get("not hex!!0000001")
	assert.Error(t, err)

	// Пустой ID при сохранении.
	err = store.Save(&UISession{Task: "x"})
	assert.Error(t, err)

	// Несуществующая сессия.
	_, err = store.Get("eeeeeeee00000005")
	assert.Error(t, err)
}

func TestAgentSessions_ListEmptyDir(t *testing.T) {
	store := NewSessionStore(t.TempDir())
	list, err := store.List(10)
	require.NoError(t, err)
	assert.Empty(t, list)
}
