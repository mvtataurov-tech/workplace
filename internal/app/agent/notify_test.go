package agent

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNotifier_Disabled(t *testing.T) {
	assert.False(t, (*Notifier)(nil).Enabled())
	assert.False(t, NewNotifier("  ").Enabled())
	require.NoError(t, NewNotifier("").Notify(&UISession{ID: "aaaaaaaa00000001"}))
}

func TestNotifier_Webhook(t *testing.T) {
	var got webhookPayload
	var contentType string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		contentType = r.Header.Get("Content-Type")
		require.NoError(t, json.NewDecoder(r.Body).Decode(&got))
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	n := NewNotifier(srv.URL)
	require.True(t, n.Enabled())

	err := n.Notify(&UISession{
		ID:     "aaaaaaaa00000001",
		Task:   "задача",
		Status: SessionStatusCompleted,
	})
	require.NoError(t, err)
	assert.Equal(t, "application/json", contentType)
	assert.Equal(t, "agent_session_finished", got.Event)
	require.NotNil(t, got.Session)
	assert.Equal(t, "aaaaaaaa00000001", got.Session.ID)
}

func TestNotifier_ServerError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	err := NewNotifier(srv.URL).Notify(&UISession{ID: "aaaaaaaa00000002"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "500")
}
