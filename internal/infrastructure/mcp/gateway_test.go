package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type rpcCall struct {
	Method string          `json:"method"`
	ID     *int            `json:"id"`
	Params json.RawMessage `json:"params"`
}

// gatewayServer — имитация шлюза: handler отвечает на запросы с id.
func gatewayServer(t *testing.T, sse bool, handle func(c rpcCall) string) (*Gateway, *httptest.Server, *[]string) {
	t.Helper()
	var auths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auths = append(auths, r.Header.Get("Authorization"))
		assert.Equal(t, "/mcp", r.URL.Path)
		assert.Contains(t, r.Header.Get("Accept"), "text/event-stream")
		var c rpcCall
		require.NoError(t, json.NewDecoder(r.Body).Decode(&c))
		if c.ID == nil { // уведомление
			w.WriteHeader(http.StatusAccepted)
			return
		}
		body := handle(c)
		if sse {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("event: message\ndata: " + body + "\n\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	cfg := GatewayConfig{ServiceConfig: ServiceConfig{Enabled: true, URL: srv.URL + "/mcp", AuthType: "bearer", Token: "jwt-123"}}
	g, err := NewGateway(cfg, fastRetry(2))
	require.NoError(t, err)
	return g, srv, &auths
}

func okHandler(c rpcCall) string {
	switch c.Method {
	case "initialize":
		return `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26"}}`
	case "tools/list":
		return `{"jsonrpc":"2.0","id":2,"result":{"tools":[{"name":"whoami","description":"кто я"},{"name":"list_services"}]}}`
	case "tools/call":
		return `{"jsonrpc":"2.0","id":3,"result":{"content":[{"type":"text","text":"привет"},{"type":"text","text":"мир"}],"isError":false}}`
	}
	return `{"jsonrpc":"2.0","id":9,"error":{"code":-32601,"message":"нет метода"}}`
}

func TestGatewayListAndCall(t *testing.T) {
	for _, sse := range []bool{false, true} {
		g, _, auths := gatewayServer(t, sse, okHandler)
		tools, err := g.ListTools(context.Background())
		require.NoError(t, err)
		require.Len(t, tools, 2)
		assert.Equal(t, "whoami", tools[0].Name)

		res, err := g.CallTool(context.Background(), "whoami", map[string]any{"a": 1})
		require.NoError(t, err)
		assert.Equal(t, "привет\nмир", res.Text)
		assert.False(t, res.IsError)
		for _, a := range *auths {
			assert.Equal(t, "Bearer jwt-123", a)
		}
	}
}

func TestGatewayInitializesOnce(t *testing.T) {
	var inits int32
	g, _, _ := gatewayServer(t, false, func(c rpcCall) string {
		if c.Method == "initialize" {
			atomic.AddInt32(&inits, 1)
		}
		return okHandler(c)
	})
	_, _ = g.ListTools(context.Background())
	_, _ = g.CallTool(context.Background(), "x", nil)
	assert.EqualValues(t, 1, atomic.LoadInt32(&inits))
}

func TestGatewayPaginationAndSession(t *testing.T) {
	var sessions []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sessions = append(sessions, r.Header.Get("Mcp-Session-Id"))
		var c rpcCall
		_ = json.NewDecoder(r.Body).Decode(&c)
		if c.ID == nil {
			w.WriteHeader(202)
			return
		}
		w.Header().Set("Mcp-Session-Id", "sess-1")
		switch {
		case c.Method == "initialize":
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`))
		case string(c.Params) == `{}`:
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{"tools":[{"name":"a"}],"nextCursor":"c2"}}`))
		default:
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":3,"result":{"tools":[{"name":"b"}]}}`))
		}
	}))
	defer srv.Close()
	g, err := NewGateway(GatewayConfig{ServiceConfig: ServiceConfig{Enabled: true, URL: srv.URL, Token: "t"}}, fastRetry(1))
	require.NoError(t, err)
	tools, err := g.ListTools(context.Background())
	require.NoError(t, err)
	assert.Len(t, tools, 2)
	assert.Equal(t, "sess-1", sessions[len(sessions)-1], "идентификатор сессии передаётся дальше")
}

func TestGatewayErrors(t *testing.T) {
	g, _, _ := gatewayServer(t, false, func(c rpcCall) string {
		if c.Method == "tools/call" {
			return `{"jsonrpc":"2.0","id":3,"result":{"content":[{"type":"text","text":"сбой сервиса"}],"isError":true}}`
		}
		return okHandler(c)
	})
	res, err := g.CallTool(context.Background(), "t", nil)
	require.NoError(t, err)
	assert.True(t, res.IsError)
	assert.Equal(t, "сбой сервиса", res.Text)

	_, err = g.CallTool(context.Background(), " ", nil)
	assert.Error(t, err)

	_, err = g.request(context.Background(), "nope", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "нет метода")
}

func TestGatewayHTTPStatus(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(401)
	}))
	defer srv.Close()
	g, err := NewGateway(GatewayConfig{ServiceConfig: ServiceConfig{Enabled: true, URL: srv.URL, Token: "bad"}}, fastRetry(3))
	require.NoError(t, err)
	_, err = g.ListTools(context.Background())
	assert.ErrorIs(t, err, ErrUnauthorized)
	assert.EqualValues(t, 1, atomic.LoadInt32(&hits), "401 не повторяется")

	var n int32
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&n, 1) == 1 {
			w.WriteHeader(503)
			return
		}
		var c rpcCall
		_ = json.NewDecoder(r.Body).Decode(&c)
		if c.ID == nil {
			w.WriteHeader(202)
			return
		}
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"tools":[]}}`))
	}))
	defer srv2.Close()
	g2, _ := NewGateway(GatewayConfig{ServiceConfig: ServiceConfig{Enabled: true, URL: srv2.URL, Token: "t"}}, fastRetry(3))
	_, err = g2.ListTools(context.Background())
	assert.NoError(t, err, "503 повторяется")
}

func TestGatewayAuthNoneAndConfigErrors(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		var c rpcCall
		_ = json.NewDecoder(r.Body).Decode(&c)
		if c.ID == nil {
			w.WriteHeader(202)
			return
		}
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"tools":[]}}`))
	}))
	defer srv.Close()
	g, err := NewGateway(GatewayConfig{ServiceConfig: ServiceConfig{Enabled: true, URL: srv.URL, AuthType: "none"}}, nil)
	require.NoError(t, err)
	_, err = g.ListTools(context.Background())
	require.NoError(t, err)
	assert.Empty(t, gotAuth)
	assert.Equal(t, "gateway", g.Name())

	_, err = NewGateway(GatewayConfig{ServiceConfig: ServiceConfig{Enabled: true, URL: srv.URL, AuthType: "basic", Username: "u", Token: "t"}}, nil)
	assert.Error(t, err)
	_, err = NewGateway(GatewayConfig{ServiceConfig: ServiceConfig{Enabled: true, URL: srv.URL, AuthType: "bearer", TokenEnv: "WP_NO_SUCH_TOKEN"}}, nil)
	assert.Error(t, err)
	_, err = NewGateway(GatewayConfig{}, nil)
	assert.Error(t, err)
}

func TestGatewayInRegistry(t *testing.T) {
	t.Setenv("GW_TOKEN", "x")
	reg, err := NewRegistryFromConfig(Config{Gateway: &GatewayConfig{ServiceConfig: ServiceConfig{
		Enabled: true, URL: "http://localhost:8080/mcp", TokenEnv: "GW_TOKEN", Timeout: "10s"}}})
	require.NoError(t, err)
	gw, ok := reg.Gateway()
	require.True(t, ok)
	assert.Equal(t, "10s", gw.cfg.timeout.String())
	_, ok = reg.Jira()
	assert.False(t, ok)

	var nilReg *Registry
	_, ok = nilReg.Gateway()
	assert.False(t, ok)
	_, ok = NewRegistry().Gateway()
	assert.False(t, ok)
}

func TestLastSSEData(t *testing.T) {
	got := lastSSEData([]byte("data: {\"a\":1}\n\nevent: x\ndata: {\"b\":\ndata: 2}\n\n"))
	assert.Equal(t, "{\"b\":\n2}", string(got))
	assert.Empty(t, lastSSEData([]byte(": ping\n")))
}
