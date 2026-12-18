package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

const maxBody = 1 << 20 // предел читаемого тела ответа

// httpClient — базовый JSON-клиент с аутентификацией, ограничением времени
// и повторами по тем же правилам, что у LLM-клиента: сетевые ошибки, 429 и
// 5xx повторяются с экспоненциальной задержкой (учитывается Retry-After),
// остальные 4xx — нет.
type httpClient struct {
	name  string
	cfg   resolved
	http  *http.Client
	retry llm.RetryConfig
	sleep func(ctx context.Context, d time.Duration) error
}

func newHTTPClient(name string, cfg resolved, retry *llm.RetryConfig) *httpClient {
	return &httpClient{
		name:  name,
		cfg:   cfg,
		http:  &http.Client{},
		retry: retry.Effective(),
		sleep: sleepCtx,
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// backoff — задержка после failed-й неудачной попытки: initial, 2·initial … ≤ max.
func (c *httpClient) backoff(failed int) time.Duration {
	d := time.Duration(c.retry.InitialDelay)
	for i := 1; i < failed; i++ {
		d *= 2
		if d >= time.Duration(c.retry.MaxDelay) {
			return time.Duration(c.retry.MaxDelay)
		}
	}
	if d > time.Duration(c.retry.MaxDelay) {
		d = time.Duration(c.retry.MaxDelay)
	}
	return d
}

// do выполняет запрос. body (если не nil) кодируется в JSON, ответ
// декодируется в out (если не nil). Каждая попытка ограничена cfg.timeout;
// общий ctx прерывает и повторы.
func (c *httpClient) do(ctx context.Context, method, path string, body, out any) error {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return fmt.Errorf("mcp: %s: кодирование запроса: %w", c.name, err)
		}
	}

	var lastErr error
	for attempt := 1; attempt <= c.retry.MaxAttempts; attempt++ {
		retryAfter, err := c.once(ctx, method, path, payload, out)
		if err == nil {
			return nil
		}
		lastErr = err
		if !retryable(err) || attempt == c.retry.MaxAttempts || ctx.Err() != nil {
			break
		}
		delay := c.backoff(attempt)
		if retryAfter > delay {
			delay = retryAfter
		}
		if err := c.sleep(ctx, delay); err != nil {
			break
		}
	}
	return lastErr
}

// retryable — стоит ли повторять запрос после ошибки.
func retryable(err error) bool {
	if apiErr, ok := err.(*APIError); ok {
		return apiErr.Status == http.StatusTooManyRequests || apiErr.Status >= 500
	}
	return true // сетевая ошибка или таймаут попытки
}

// once — одна попытка. Возвращает Retry-After из ответа, если он был.
func (c *httpClient) once(ctx context.Context, method, path string, payload []byte, out any) (time.Duration, error) {
	reqCtx, cancel := context.WithTimeout(ctx, c.cfg.timeout)
	defer cancel()

	var rd io.Reader
	if payload != nil {
		rd = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(reqCtx, method, c.cfg.baseURL+path, rd)
	if err != nil {
		return 0, fmt.Errorf("mcp: %s: запрос: %w", c.name, err)
	}
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	switch c.cfg.authType {
	case AuthBearer:
		req.Header.Set("Authorization", "Bearer "+c.cfg.token)
	default:
		req.SetBasicAuth(c.cfg.username, c.cfg.token)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		// Текст ошибки net/http содержит URL, но не заголовки: токен не утекает.
		return 0, fmt.Errorf("mcp: %s: %w", c.name, err)
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return 0, fmt.Errorf("mcp: %s: чтение ответа: %w", c.name, err)
	}
	if resp.StatusCode >= 300 {
		return parseRetryAfter(resp.Header.Get("Retry-After")), &APIError{
			System: c.name, Status: resp.StatusCode, Body: shorten(string(data), 200),
		}
	}
	if out == nil || len(bytes.TrimSpace(data)) == 0 {
		return 0, nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return 0, fmt.Errorf("mcp: %s: разбор ответа: %w", c.name, err)
	}
	return 0, nil
}

func parseRetryAfter(v string) time.Duration {
	if secs, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second
	}
	return 0
}

func shorten(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
