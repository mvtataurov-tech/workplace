package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// SystemGateway — имя клиента MCP-шлюза в реестре.
const SystemGateway = "gateway"

// Версия протокола MCP и размер ответа инструмента, который читается целиком.
const (
	gatewayProtocolVersion = "2025-03-26"
	// gatewayDefaultTimeout больше общего: инструменты шлюза ходят в сервисы.
	gatewayDefaultTimeout = 30 * time.Second
	// AuthNone — шлюз без Bearer (только dev-режим шлюза, MCP_DEV_MODE=true).
	AuthNone = "none"
)

// GatewayConfig — секция mcp.gateway: адрес MCP-шлюза
// (https://github.com/mvtataurov-tech/mcp-gateway), Streamable HTTP /mcp.
// Токен — Bearer JWT пользователя из окружения (token_env); шлюз сам
// обменивает его на токены сервисов.
type GatewayConfig struct {
	ServiceConfig `yaml:",inline"`
}

// GatewayTool — инструмент, опубликованный шлюзом.
type GatewayTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

// GatewayResult — результат вызова инструмента: текст и признак ошибки
// инструмента (isError), отличной от ошибки транспорта.
type GatewayResult struct {
	Text    string
	IsError bool
}

// Gateway — MCP-клиент шлюза (JSON-RPC 2.0 поверх Streamable HTTP).
// Шлюз stateless: сессия не нужна, но если сервер выдал Mcp-Session-Id,
// он передаётся в следующих запросах. Безопасен для параллельных вызовов.
type Gateway struct {
	*httpClient
	mu        sync.Mutex
	nextID    int
	ready     bool
	sessionID string
}

// NewGateway создаёт клиента шлюза. Для auth_type: none токен не нужен.
func NewGateway(cfg GatewayConfig, retry *llm.RetryConfig) (*Gateway, error) {
	var r resolved
	var err error
	if strings.EqualFold(strings.TrimSpace(cfg.AuthType), AuthNone) {
		sc := cfg.ServiceConfig
		sc.AuthType, sc.Token, sc.TokenEnv = AuthBearer, "-", ""
		if r, err = sc.resolve(SystemGateway); err != nil {
			return nil, err
		}
		r.authType, r.token = AuthNone, ""
	} else if r, err = cfg.ServiceConfig.resolve(SystemGateway); err != nil {
		return nil, err
	}
	if r.authType == AuthBasic {
		return nil, fmt.Errorf("mcp: %s: поддерживается bearer (или none)", SystemGateway)
	}
	if strings.TrimSpace(cfg.Timeout) == "" {
		r.timeout = gatewayDefaultTimeout
	}
	return &Gateway{httpClient: newHTTPClient(SystemGateway, r, retry)}, nil
}

// Name реализует имя клиента в реестре.
func (g *Gateway) Name() string { return SystemGateway }

type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      *int   `json:"id,omitempty"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcResponse struct {
	ID     *int            `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// ListTools возвращает инструменты шлюза (со всеми страницами).
func (g *Gateway) ListTools(ctx context.Context) ([]GatewayTool, error) {
	var all []GatewayTool
	cursor := ""
	for page := 0; page < 20; page++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		raw, err := g.call(ctx, "tools/list", params)
		if err != nil {
			return nil, err
		}
		var res struct {
			Tools      []GatewayTool `json:"tools"`
			NextCursor string        `json:"nextCursor"`
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			return nil, fmt.Errorf("mcp: gateway: разбор tools/list: %w", err)
		}
		all = append(all, res.Tools...)
		if res.NextCursor == "" {
			break
		}
		cursor = res.NextCursor
	}
	return all, nil
}

// CallTool вызывает инструмент шлюза с аргументами args (объект JSON).
func (g *Gateway) CallTool(ctx context.Context, name string, args map[string]any) (*GatewayResult, error) {
	if strings.TrimSpace(name) == "" {
		return nil, errors.New("mcp: gateway: не задано имя инструмента")
	}
	if args == nil {
		args = map[string]any{}
	}
	raw, err := g.call(ctx, "tools/call", map[string]any{"name": name, "arguments": args})
	if err != nil {
		return nil, err
	}
	var res struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, fmt.Errorf("mcp: gateway: разбор tools/call: %w", err)
	}
	var parts []string
	for _, c := range res.Content {
		if c.Type == "text" || c.Type == "" {
			parts = append(parts, c.Text)
		}
	}
	return &GatewayResult{Text: strings.Join(parts, "\n"), IsError: res.IsError}, nil
}

// call выполняет запрос после (однократной) инициализации.
func (g *Gateway) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	if err := g.ensureInit(ctx); err != nil {
		return nil, err
	}
	return g.request(ctx, method, params)
}

func (g *Gateway) ensureInit(ctx context.Context) error {
	g.mu.Lock()
	ready := g.ready
	g.mu.Unlock()
	if ready {
		return nil
	}
	if _, err := g.request(ctx, "initialize", map[string]any{
		"protocolVersion": gatewayProtocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "workplace", "version": "1"},
	}); err != nil {
		return err
	}
	// Уведомление: ответа с телом нет. Сбой не критичен для stateless-шлюза.
	_, _ = g.post(ctx, mustJSON(rpcRequest{JSONRPC: "2.0", Method: "notifications/initialized"}))
	g.mu.Lock()
	g.ready = true
	g.mu.Unlock()
	return nil
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

// request отправляет запрос JSON-RPC и возвращает result.
func (g *Gateway) request(ctx context.Context, method string, params any) (json.RawMessage, error) {
	g.mu.Lock()
	g.nextID++
	id := g.nextID
	g.mu.Unlock()

	body, err := g.post(ctx, mustJSON(rpcRequest{JSONRPC: "2.0", ID: &id, Method: method, Params: params}))
	if err != nil {
		return nil, err
	}
	var resp rpcResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("mcp: gateway: разбор ответа: %w", err)
	}
	if resp.Error != nil {
		return nil, fmt.Errorf("mcp: gateway: %s: %s (код %d)", method, resp.Error.Message, resp.Error.Code)
	}
	return resp.Result, nil
}

// post — HTTP POST с повторами. Ответ text/event-stream сводится к JSON
// последнего события data:.
func (g *Gateway) post(ctx context.Context, payload []byte) ([]byte, error) {
	var lastErr error
	for attempt := 1; attempt <= g.retry.MaxAttempts; attempt++ {
		body, retryAfter, err := g.postOnce(ctx, payload)
		if err == nil {
			return body, nil
		}
		lastErr = err
		if !retryable(err) || attempt == g.retry.MaxAttempts || ctx.Err() != nil {
			break
		}
		delay := g.backoff(attempt)
		if retryAfter > delay {
			delay = retryAfter
		}
		if err := g.sleep(ctx, delay); err != nil {
			break
		}
	}
	return nil, lastErr
}

func (g *Gateway) postOnce(ctx context.Context, payload []byte) ([]byte, time.Duration, error) {
	reqCtx, cancel := context.WithTimeout(ctx, g.cfg.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, g.cfg.baseURL, bytes.NewReader(payload))
	if err != nil {
		return nil, 0, fmt.Errorf("mcp: gateway: запрос: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if g.cfg.authType == AuthBearer {
		req.Header.Set("Authorization", "Bearer "+g.cfg.token)
	}
	g.mu.Lock()
	if g.sessionID != "" {
		req.Header.Set("Mcp-Session-Id", g.sessionID)
	}
	g.mu.Unlock()

	resp, err := g.http.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("mcp: gateway: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, 0, fmt.Errorf("mcp: gateway: чтение ответа: %w", err)
	}
	if resp.StatusCode >= 300 {
		return nil, parseRetryAfter(resp.Header.Get("Retry-After")), &APIError{
			System: SystemGateway, Status: resp.StatusCode, Body: shorten(string(data), 200),
		}
	}
	if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
		g.mu.Lock()
		g.sessionID = sid
		g.mu.Unlock()
	}
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		return lastSSEData(data), 0, nil
	}
	return data, 0, nil
}

// lastSSEData возвращает данные последнего события потока SSE.
func lastSSEData(stream []byte) []byte {
	var last, cur []string
	sc := bufio.NewScanner(bytes.NewReader(stream))
	sc.Buffer(make([]byte, 0, 64<<10), maxBody)
	flush := func() {
		if len(cur) > 0 {
			last, cur = cur, nil
		}
	}
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			flush()
		case strings.HasPrefix(line, "data:"):
			cur = append(cur, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
	}
	flush()
	return []byte(strings.Join(last, "\n"))
}
