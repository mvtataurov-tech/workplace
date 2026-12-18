//go:build integration

package integration

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/app"
	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/mcp"
)

// Смена статуса истории в настоящем трекере уходит в Jira (httptest):
// связь берётся лениво из артефакта, итоговый статус — последний.
func TestStoryStatusReachesJira(t *testing.T) {
	var mu sync.Mutex
	status := "To Do"
	var transitions []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost:
			var body struct {
				Transition struct{ ID string } `json:"transition"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			transitions = append(transitions, body.Transition.ID)
			status = map[string]string{"1": "In Progress", "2": "Done"}[body.Transition.ID]
			w.WriteHeader(http.StatusNoContent)
		case strings.HasSuffix(r.URL.Path, "/transitions"):
			_, _ = w.Write([]byte(`{"transitions":[{"id":"1","name":"a","to":{"name":"In Progress"}},{"id":"2","name":"b","to":{"name":"Done"}}]}`))
		default:
			_, _ = w.Write([]byte(`{"key":"WP-7","fields":{"status":{"name":"` + status + `"}}}`))
		}
	}))
	defer srv.Close()

	jira, err := mcp.NewJira(mcp.JiraConfig{
		ServiceConfig: mcp.ServiceConfig{Enabled: true, URL: srv.URL + "/rest/api/3", AuthType: "basic", Username: "u", Token: "t"},
		ProjectKey:    "WP",
	}, &llm.RetryConfig{MaxAttempts: 1})
	require.NoError(t, err)

	p := newProject(t)
	svc, ts := newTasks(t, p)
	require.NoError(t, svc.CreateStory(&domain.Story{ID: "story_login", ParentID: "feature_auth", Title: "Вход"}))

	arts := fakeStore{"story_login": {ID: "story_login", Metadata: map[string]string{
		domain.MetaExternalID: "WP-7", domain.MetaExternalSystem: domain.SystemJira}}}
	sync := app.NewStatusSync(ts, arts, jira, func(m string) { t.Log(m) })
	svc.SetStatusHook(sync.OnStatusChanged)

	require.NoError(t, svc.SetStoryStatus("story_login", domain.TaskInProgress))
	require.NoError(t, svc.SetStoryStatus("story_login", domain.TaskDone))
	sync.Wait()

	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, "Done", status)
	st, err := ts.LoadStory("story_login")
	require.NoError(t, err)
	assert.Equal(t, "WP-7", st.ExternalID, "связь сохранена в истории")
	assert.Equal(t, domain.TaskDone, st.Status)
}

type fakeStore map[string]domain.Artifact

func (f fakeStore) Load(id string) (*domain.Artifact, error) {
	a, ok := f[id]
	if !ok {
		return nil, assert.AnError
	}
	return &a, nil
}
