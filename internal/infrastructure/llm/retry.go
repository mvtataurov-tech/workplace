package llm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	openai "github.com/sashabaranov/go-openai"
)

// Значения повторов по умолчанию.
const (
	DefaultRetryAttempts     = 3
	DefaultRetryInitialDelay = time.Second
	DefaultRetryMaxDelay     = 8 * time.Second

	// maxRetryAfter — дольше этого срока Retry-After не ждём: возвращаем
	// ошибку, а не подвешиваем пользователя.
	maxRetryAfter = 2 * time.Minute

	// maxTruncations — сколько раз подряд обрезаем слишком большой контекст.
	maxTruncations = 3
)

// RetryConfig — настройки повторов запроса (секция llm.retry).
//
//	llm:
//	  retry:
//	    max_attempts: 3
//	    initial_delay: 1s
//	    max_delay: 8s
type RetryConfig struct {
	MaxAttempts  int      `json:"maxAttempts,omitempty" yaml:"max_attempts"`   // всего попыток (1 — без повторов)
	InitialDelay Duration `json:"initialDelay,omitempty" yaml:"initial_delay"` // задержка перед 2-й попыткой
	MaxDelay     Duration `json:"maxDelay,omitempty" yaml:"max_delay"`         // потолок экспоненциальной задержки
}

// Effective подставляет значения по умолчанию (nil-получатель допустим).
func (r *RetryConfig) Effective() RetryConfig {
	var out RetryConfig
	if r != nil {
		out = *r
	}
	if out.MaxAttempts <= 0 {
		out.MaxAttempts = DefaultRetryAttempts
	}
	if out.InitialDelay <= 0 {
		out.InitialDelay = Duration(DefaultRetryInitialDelay)
	}
	if out.MaxDelay <= 0 {
		out.MaxDelay = Duration(DefaultRetryMaxDelay)
	}
	if out.MaxDelay < out.InitialDelay {
		out.MaxDelay = out.InitialDelay
	}
	return out
}

// Validate проверяет значения.
func (r RetryConfig) Validate() error {
	if r.MaxAttempts < 0 || r.MaxAttempts > 10 {
		return fmt.Errorf("max_attempts: допустимо 0–10 (0 — по умолчанию %d)", DefaultRetryAttempts)
	}
	if r.InitialDelay < 0 || r.MaxDelay < 0 {
		return fmt.Errorf("задержки не могут быть отрицательными")
	}
	return nil
}

// backoff возвращает задержку после failed-й неудачной попытки (1-based):
// initial, 2·initial, 4·initial … не больше max_delay.
func (r RetryConfig) backoff(failed int) time.Duration {
	d := r.InitialDelay.D()
	for i := 1; i < failed; i++ {
		d *= 2
		if d >= r.MaxDelay.D() {
			return r.MaxDelay.D()
		}
	}
	if d > r.MaxDelay.D() {
		d = r.MaxDelay.D()
	}
	return d
}

// --- События и журнал -------------------------------------------------------

// EventKind — вид события клиента.
type EventKind string

const (
	EventRetry     EventKind = "retry"      // повтор после ошибки
	EventRateLimit EventKind = "rate_limit" // ожидание после 429
	EventTruncate  EventKind = "truncate"   // контекст обрезан
	EventFallback  EventKind = "fallback"   // переключение на запасную модель
	EventFailed    EventKind = "failed"     // запрос окончательно не удался
	EventCacheHit  EventKind = "cache_hit"  // ответ из кэша
)

// Event — событие жизненного цикла запроса.
type Event struct {
	Kind        EventKind
	Op          string        // chat | stream
	Model       string        // модель, к которой относится событие
	NextModel   string        // запасная модель (EventFallback)
	Attempt     int           // номер неудавшейся попытки
	MaxAttempts int           // всего попыток
	Delay       time.Duration // сколько ждём перед повтором
	Tokens      int           // токенов после обрезки (EventTruncate) / сэкономлено (EventCacheHit)
	Err         error
}

// Message возвращает текст для пользователя.
func (e Event) Message() string {
	secs := int((e.Delay + time.Second - 1) / time.Second)
	switch e.Kind {
	case EventRateLimit:
		return fmt.Sprintf("Превышен лимит, ждем %d сек. (попытка %d из %d)", secs, e.Attempt+1, e.MaxAttempts)
	case EventRetry:
		return fmt.Sprintf("%s. Повтор через %d сек. (попытка %d из %d)", describeErr(e.Err), secs, e.Attempt+1, e.MaxAttempts)
	case EventTruncate:
		return fmt.Sprintf("Контекст обрезан до %d токенов, повторяю запрос", e.Tokens)
	case EventFallback:
		return fmt.Sprintf("Модель %s недоступна, переключаюсь на %s", e.Model, e.NextModel)
	case EventFailed:
		return "Запрос не удался: " + describeErr(e.Err)
	case EventCacheHit:
		return fmt.Sprintf("Ответ из кэша (сэкономлено токенов: %d)", e.Tokens)
	}
	return string(e.Kind)
}

// describeErr — короткая причина ошибки для сообщения пользователю.
func describeErr(err error) string {
	info := classify(err)
	switch {
	case info.rateLimit:
		return "Превышен лимит запросов"
	case info.timeout:
		return "Таймаут запроса"
	case info.status >= 500:
		return fmt.Sprintf("Ошибка сервера (%d)", info.status)
	case info.network:
		return "Сетевая ошибка"
	case err != nil:
		return err.Error()
	}
	return "ошибка"
}

// EventLogger принимает события клиента (журнал).
type EventLogger interface {
	LogEvent(Event)
}

// secretRe — ключи API в тексте ошибок (sk-..., Bearer ...) маскируются.
var secretRe = regexp.MustCompile(`(?i)(sk-[A-Za-z0-9_\-]{6,}|bearer\s+[A-Za-z0-9._~+/=\-]{8,}|gh[pousr]_[A-Za-z0-9]{10,}|github_pat_[A-Za-z0-9_]{10,}|xox[abprs]-[A-Za-z0-9\-]{8,}|AKIA[0-9A-Z]{12,}|(?:api[_-]?key|apikey|token|secret|password)["']?\s*[:=]\s*["']?[^\s"',;&]{4,})`)

// Redact маскирует секреты в строке.
func Redact(s string) string { return secretRe.ReplaceAllString(s, "***") }

// --- Классификация ошибок ------------------------------------------------------

// errInfo — разбор ошибки запроса.
type errInfo struct {
	status      int  // HTTP-статус (0 — не HTTP-ошибка)
	rateLimit   bool // 429 (кроме исчерпанной квоты)
	timeout     bool
	network     bool
	ctxLength   bool // запрос превысил окно контекста модели
	ctxLimit    int  // окно контекста из текста ошибки (0 — неизвестно)
	modelAbsent bool // модель не найдена / недоступна
	quota       bool // исчерпана квота: повтор бесполезен
}

// retryable — имеет ли смысл повторить тот же запрос.
func (i errInfo) retryable() bool {
	if i.quota || i.ctxLength {
		return false
	}
	return i.rateLimit || i.timeout || i.network || i.status >= 500 || i.status == http.StatusRequestTimeout
}

var ctxLimitRe = regexp.MustCompile(`(?i)maximum context length is (\d+)`)

// classify разбирает «сырую» ошибку go-openai.
func classify(err error) errInfo {
	var info errInfo
	if err == nil {
		return info
	}
	var apiErr *openai.APIError
	var reqErr *openai.RequestError
	var msg, code string
	switch {
	case errors.As(err, &apiErr):
		info.status, msg = apiErr.HTTPStatusCode, apiErr.Message
		if c, ok := apiErr.Code.(string); ok {
			code = c
		}
		if apiErr.Type == "insufficient_quota" || code == "insufficient_quota" {
			info.quota = true
		}
	case errors.As(err, &reqErr):
		info.status, msg = reqErr.HTTPStatusCode, reqErr.Error()
	}
	low := strings.ToLower(msg + " " + code)

	if info.status == http.StatusTooManyRequests && !info.quota {
		info.rateLimit = true
	}
	if info.status == http.StatusBadRequest || info.status == http.StatusRequestEntityTooLarge || info.status == 0 {
		if strings.Contains(low, "context_length_exceeded") || strings.Contains(low, "context length") ||
			strings.Contains(low, "context window") || strings.Contains(low, "too many tokens") ||
			strings.Contains(low, "reduce the length") || strings.Contains(low, "maximum context") {
			info.ctxLength = true
			if m := ctxLimitRe.FindStringSubmatch(msg); m != nil {
				info.ctxLimit, _ = strconv.Atoi(m[1])
			}
		}
	}
	// 404 сам по себе — неверный путь/адрес, а не отсутствие модели: переключаемся
	// на запасную модель, только если ошибка говорит именно о модели.
	if code == "model_not_found" || strings.Contains(low, "model_not_found") ||
		(info.status == http.StatusNotFound && strings.Contains(low, "model")) {
		info.modelAbsent = true
	}
	if errors.Is(err, context.DeadlineExceeded) || isTimeout(err) {
		info.timeout = true
	}
	if info.status == 0 && !info.timeout && !info.ctxLength {
		var urlErr *url.Error
		var netErr net.Error
		info.network = errors.As(err, &urlErr) || errors.As(err, &netErr) ||
			errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF)
	}
	return info
}

// --- Retry-After --------------------------------------------------------------

type metaKey struct{}

// respMeta собирает заголовки ответа, недоступные через ошибку go-openai.
type respMeta struct {
	mu         sync.Mutex
	retryAfter time.Duration
}

func (m *respMeta) set(d time.Duration) {
	m.mu.Lock()
	m.retryAfter = d
	m.mu.Unlock()
}

func (m *respMeta) get() time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.retryAfter
}

// metaTransport запоминает Retry-After ответов 429/503 в respMeta запроса.
type metaTransport struct {
	base http.RoundTripper
	now  func() time.Time
}

func (t metaTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err == nil && (resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable) {
		if m, ok := req.Context().Value(metaKey{}).(*respMeta); ok {
			if d, ok := ParseRetryAfter(resp.Header.Get("Retry-After"), t.now()); ok {
				m.set(d)
			}
		}
	}
	return resp, err
}

// ParseRetryAfter разбирает заголовок Retry-After: секунды или HTTP-дата.
func ParseRetryAfter(v string, now time.Time) (time.Duration, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, false
	}
	if secs, err := strconv.Atoi(v); err == nil {
		if secs < 0 {
			return 0, false
		}
		return time.Duration(secs) * time.Second, true
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := t.Sub(now); d > 0 {
			return d, true
		}
		return 0, true
	}
	return 0, false
}

// sleepCtx ждёт d или отмены контекста.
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

// --- Обрезка контекста ------------------------------------------------------------

const truncMarker = "\n[...контекст обрезан...]\n"

// truncateMessages уменьшает диалог до budget токенов (оценка EstimateTokens):
// сначала выбрасываются самые старые сообщения (системные и последнее
// остаются), затем обрезается середина самого длинного сообщения.
// Возвращает новый диалог и оценку его размера; ok=false, если уменьшить
// нечего.
func truncateMessages(msgs []Message, budget int) ([]Message, int, bool) {
	if budget < 16 {
		budget = 16
	}
	out := append([]Message(nil), msgs...)
	changed := false

	// 1. Старые сообщения (кроме системных и последнего).
	for EstimateMessagesTokens(out) > budget {
		idx := -1
		for i := 0; i < len(out)-1; i++ {
			if out[i].Role != "system" {
				idx = i
				break
			}
		}
		if idx < 0 {
			break
		}
		out = append(out[:idx], out[idx+1:]...)
		changed = true
	}

	// 2. Середина самого длинного сообщения.
	for guard := 0; guard < 8 && EstimateMessagesTokens(out) > budget; guard++ {
		longest := 0
		for i := range out {
			if len([]rune(out[i].Content)) > len([]rune(out[longest].Content)) {
				longest = i
			}
		}
		runes := []rune(out[longest].Content)
		cut := (EstimateMessagesTokens(out)-budget)*3 + len([]rune(truncMarker))
		if cut >= len(runes) {
			cut = len(runes) / 2
		}
		if cut <= 0 {
			break
		}
		keep := len(runes) - cut
		head := keep * 2 / 5
		tail := keep - head
		out[longest].Content = string(runes[:head]) + truncMarker + string(runes[len(runes)-tail:])
		changed = true
	}

	if !changed {
		return msgs, EstimateMessagesTokens(msgs), false
	}
	return out, EstimateMessagesTokens(out), true
}
