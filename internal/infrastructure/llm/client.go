package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	openai "github.com/sashabaranov/go-openai"

	"github.com/mvtataurov-tech/workplace/internal/pkg/metrics"
	"github.com/mvtataurov-tech/workplace/internal/pkg/ttlcache"
)

// Классифицированные ошибки клиента.
var (
	// ErrTimeout — истёк таймаут запроса (контекст или HTTP-клиент).
	ErrTimeout = errors.New("llm: таймаут запроса")

	// ErrNetwork — сетевая ошибка (соединение, DNS и т.п.).
	ErrNetwork = errors.New("llm: сетевая ошибка")
)

// LLMClient — реализация LLMProvider поверх go-openai.
// Подходит для любого OpenAI-совместимого API (OpenAI, LM Studio, Ollama).
//
// Клиент повторяет запросы при таймаутах, 429 и 5xx (retry.go), обрезает
// слишком большой контекст, переключается на запасную модель и, если
// передан кэш, отвечает из него без обращения к API.
//
// Производительность: HTTP-пул соединений (DefaultTransport), TTL-кэш
// списка моделей (models.go) и метрики длительностей/ошибок каждого запроса
// (op = llm.chat / llm.stream / llm.chat_tools).
type LLMClient struct {
	config Config
	client *openai.Client // запросы Chat (общий таймаут)

	// streamClient — клиент для Stream: без общего таймаута на тело ответа.
	streamClient *openai.Client

	// models — TTL-кэш списка моделей (ListModels).
	models *ttlcache.Cache[[]string]

	retry   RetryConfig                                      // действующие настройки повторов
	cache   *Cache                                           // кэш ответов (nil — без кэша)
	logger  EventLogger                                      // журнал событий (nil — без журнала)
	handler func(Event)                                      // глобальный обработчик событий
	sleep   func(ctx context.Context, d time.Duration) error // ожидание (подменяется в тестах)
	now     func() time.Time
}

// Проверка реализации интерфейса на этапе компиляции.
var _ LLMProvider = (*LLMClient)(nil)

// NewLLMClient создаёт клиент с указанной конфигурацией. Необязательный
// второй аргумент — кэш ответов:
//
//	client := NewLLMClient(config, NewCache(".workplace/cache/llm"))
func NewLLMClient(config Config, cache ...*Cache) *LLMClient {
	cfg := config.WithDefaults()
	c := &LLMClient{
		config: cfg,
		retry:  cfg.Retry.Effective(),
		sleep:  sleepCtx,
		now:    time.Now,
		models: ttlcache.New[[]string](ModelListTTL),
	}
	for _, ch := range cache {
		if ch != nil {
			c.cache = ch
			break
		}
	}

	// Пул соединений: явный транспорт с MaxIdleConnsPerHost вместо
	// http.DefaultTransport (там всего 2 idle-соединения на хост).
	base := cfg.Transport
	if base == nil {
		base = DefaultTransport()
	}

	openaiCfg := openai.DefaultConfig(cfg.APIKey)
	openaiCfg.BaseURL = cfg.Endpoint // endpoint для LM Studio / Ollama

	// HTTP-клиент с общим таймаутом на запрос; транспорт запоминает Retry-After.
	openaiCfg.HTTPClient = &http.Client{Timeout: cfg.Timeout, Transport: metaTransport{base: base, now: c.clock}}

	// Для стриминга общий таймаут http.Client не годится: он ограничивает и
	// чтение тела, то есть обрывал бы любой ответ длиннее Timeout. Здесь
	// таймаут действует на ожидание заголовков ответа, а длительность потока
	// ограничивается отменой контекста.
	streamCfg := openaiCfg
	streamBase := cfg.Transport
	if streamBase == nil {
		t := DefaultTransport()
		t.ResponseHeaderTimeout = cfg.Timeout
		streamBase = t
	}
	streamCfg.HTTPClient = &http.Client{Transport: metaTransport{base: streamBase, now: c.clock}}

	c.client = openai.NewClientWithConfig(openaiCfg)
	c.streamClient = openai.NewClientWithConfig(streamCfg)
	return c
}

func (c *LLMClient) clock() time.Time { return c.now() }

// SetCache подключает кэш ответов (nil отключает).
func (c *LLMClient) SetCache(cache *Cache) { c.cache = cache }

// Cache возвращает подключённый кэш (nil, если его нет).
func (c *LLMClient) Cache() *Cache { return c.cache }

// SetLogger подключает журнал событий (повторы, ошибки, смена модели).
func (c *LLMClient) SetLogger(l EventLogger) { c.logger = l }

// SetEventHandler задаёт обработчик событий для всех запросов клиента.
func (c *LLMClient) SetEventHandler(h func(Event)) { c.handler = h }

// CacheProvider — провайдер, у которого есть кэш (для команд /cache-stats
// и /clear-cache).
type CacheProvider interface {
	Cache() *Cache
}

// CacheOf возвращает кэш провайдера или nil.
func CacheOf(p LLMProvider) *Cache {
	if cp, ok := p.(CacheProvider); ok {
		return cp.Cache()
	}
	return nil
}

// Config возвращает копию конфигурации клиента.
func (c *LLMClient) Config() Config {
	return c.config
}

// Chat отправляет диалог и возвращает полный ответ (непоточный режим).
// Если ответ есть в кэше, API не вызывается. Длительность и класс ошибки
// пишутся в метрики (op = llm.chat).
func (c *LLMClient) Chat(ctx context.Context, messages []Message, opts ChatOptions) (*Response, error) {
	start := time.Now()
	resp, err := c.doChat(ctx, messages, opts)
	observeRequest("chat", start, err)
	return resp, err
}

// doChat — тело Chat без обёртки метрик.
func (c *LLMClient) doChat(ctx context.Context, messages []Message, opts ChatOptions) (*Response, error) {
	key := c.cacheKey(messages, opts)
	if cached, ok := c.cacheLookup(key, opts); ok {
		return &Response{
			Content: cached.Response, Model: cached.Model,
			PromptTokens: cached.PromptTokens, CompletionTokens: cached.CompletionTokens,
			FinishReason: cached.FinishReason, Cached: true,
		}, nil
	}

	resp, run, err := runWithRetry(ctx, c, "chat", messages, opts,
		func(ctx context.Context, req openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
			return c.client.CreateChatCompletion(ctx, req)
		})
	if err != nil {
		return nil, err
	}
	if len(resp.Choices) == 0 {
		return nil, fmt.Errorf("chat: API вернул пустой список choices")
	}

	content, inline := SplitReasoning(resp.Choices[0].Message.Content)
	reasoning := resp.Choices[0].Message.ReasoningContent
	if reasoning == "" {
		reasoning = inline
	}
	out := &Response{
		Content:          content,
		Reasoning:        reasoning,
		Model:            resp.Model,
		PromptTokens:     resp.Usage.PromptTokens,
		CompletionTokens: resp.Usage.CompletionTokens,
		FinishReason:     string(resp.Choices[0].FinishReason),
	}
	if out.Model == "" {
		out.Model = run.Model
	}
	if strings.TrimSpace(out.Content) == "" && out.FinishReason == "length" {
		return nil, limitExhaustedError(reasoning != "")
	}
	// Ответ, оборванный по длине, не кэшируем: он неполный.
	if out.FinishReason != "length" && run.cacheable() {
		c.cacheStore(key, opts, CacheEntry{
			Response: out.Content, Model: out.Model,
			PromptTokens: out.PromptTokens, CompletionTokens: out.CompletionTokens,
			FinishReason: out.FinishReason,
		})
	}
	return out, nil
}

// ChatWithTools отправляет диалог с инструментами Function Calling. Модель
// может вернуть вызовы инструментов (Response.ToolCalls) вместо текстового
// ответа; результаты выполняются приложением и передаются обратно новыми
// сообщениями role "tool" до получения финального ответа (цикл ведёт
// вызывающая сторона, например QwenValidator).
//
// Кэш здесь не используется: ключ кэша не учитывает список инструментов,
// а диалоги с инструментами короткоживущие (цикл валидатора на один прогон).
func (c *LLMClient) ChatWithTools(ctx context.Context, messages []Message, tools []Tool, opts ChatOptions) (*Response, error) {
	start := time.Now()
	resp, err := c.doChatWithTools(ctx, messages, tools, opts)
	observeRequest("chat_tools", start, err)
	return resp, err
}

func (c *LLMClient) doChatWithTools(ctx context.Context, messages []Message, tools []Tool, opts ChatOptions) (*Response, error) {
	opts.Tools = tools // buildRequest кладёт инструменты в запрос

	resp, run, err := runWithRetry(ctx, c, "chat_tools", messages, opts,
		func(ctx context.Context, req openai.ChatCompletionRequest) (openai.ChatCompletionResponse, error) {
			return c.client.CreateChatCompletion(ctx, req)
		})
	if err != nil {
		return nil, err
	}
	if len(resp.Choices) == 0 {
		return nil, fmt.Errorf("chat_tools: API вернул пустой список choices")
	}

	choice := resp.Choices[0]
	content, inline := SplitReasoning(choice.Message.Content)
	reasoning := choice.Message.ReasoningContent
	if reasoning == "" {
		reasoning = inline
	}

	out := &Response{
		Content:          content,
		Reasoning:        reasoning,
		Model:            resp.Model,
		PromptTokens:     resp.Usage.PromptTokens,
		CompletionTokens: resp.Usage.CompletionTokens,
		FinishReason:     string(choice.FinishReason),
		ToolCalls:        parseToolCalls(choice.Message.ToolCalls),
	}
	if out.Model == "" {
		out.Model = run.Model
	}

	// Пустой текст допустим, когда модель вызывает инструменты (раунд
	// tool_calls без пояснений) — ошибка только для оборванного length.
	if strings.TrimSpace(out.Content) == "" && len(out.ToolCalls) == 0 && out.FinishReason == "length" {
		return nil, limitExhaustedError(reasoning != "")
	}
	return out, nil
}

// parseToolCalls преобразует вызовы go-openai в ToolCall: аргументы —
// JSON-строка wire-формата → map. Битый JSON аргументов даёт пустую карту
// (инструмент сообщит о недостающих аргументах).
func parseToolCalls(calls []openai.ToolCall) []ToolCall {
	if len(calls) == 0 {
		return nil
	}
	out := make([]ToolCall, 0, len(calls))
	for _, tc := range calls {
		call := ToolCall{ID: tc.ID, Name: tc.Function.Name, Arguments: map[string]interface{}{}}
		if tc.Function.Arguments != "" {
			_ = json.Unmarshal([]byte(tc.Function.Arguments), &call.Arguments)
		}
		out = append(out, call)
	}
	return out
}

// terminalGrace — сколько ждать потребителя с завершающим чанком после
// отмены контекста.
const terminalGrace = 200 * time.Millisecond

// Stream отправляет диалог и возвращает канал потоковых фрагментов.
// Канал закрывается после получения [DONE] или при ошибке —
// в последнем чанке будет Done == true (и, возможно, Err).
//
// В метрики (op = llm.stream) пишется длительность установки соединения
// и ошибки до первого фрагмента; ошибки чтения потока приходят через
// канал (StreamChunk.Err).
func (c *LLMClient) Stream(ctx context.Context, messages []Message, opts ChatOptions) (<-chan StreamChunk, error) {
	start := time.Now()
	ch, err := c.doStream(ctx, messages, opts)
	observeRequest("stream", start, err)
	return ch, err
}

func (c *LLMClient) doStream(ctx context.Context, messages []Message, opts ChatOptions) (<-chan StreamChunk, error) {
	key := c.cacheKey(messages, opts)
	if cached, ok := c.cacheLookup(key, opts); ok {
		return replayCached(ctx, cached), nil
	}

	// Повторы действуют на этапе установки соединения: после первого
	// фрагмента ответа повторять поздно — пользователь уже видит текст.
	stream, run, err := runWithRetry(ctx, c, "stream", messages, opts,
		func(ctx context.Context, req openai.ChatCompletionRequest) (*openai.ChatCompletionStream, error) {
			if opts.StreamUsage {
				req.StreamOptions = &openai.StreamOptions{IncludeUsage: true}
			}
			return c.streamClient.CreateChatCompletionStream(ctx, req)
		})
	if err != nil {
		return nil, err
	}

	out := make(chan StreamChunk)
	go c.pumpStream(ctx, stream, out, func(content string, usage *Usage, finish string) {
		// Оборванный по длине ответ, ответ запасной модели и ответ на
		// обрезанный диалог под ключом исходного запроса не хранятся.
		if finish == "length" || !run.cacheable() {
			return
		}
		entry := CacheEntry{Response: content, Model: run.Model, FinishReason: finish}
		if usage != nil {
			entry.PromptTokens, entry.CompletionTokens = usage.PromptTokens, usage.CompletionTokens
		} else {
			entry.PromptTokens = EstimateMessagesTokens(messages)
			entry.CompletionTokens = EstimateTokens(content)
		}
		c.cacheStore(key, opts, entry)
	})
	return out, nil
}

// replayCached выдаёт закэшированный ответ потоком: один фрагмент с текстом,
// статистика токенов и завершающий чанк.
func replayCached(ctx context.Context, e *CacheEntry) <-chan StreamChunk {
	ch := make(chan StreamChunk)
	go func() {
		defer close(ch)
		send := func(chunk StreamChunk) bool {
			select {
			case ch <- chunk:
				return true
			case <-ctx.Done():
				return false
			}
		}
		if !send(StreamChunk{Content: e.Response, Cached: true}) {
			return
		}
		if e.CompletionTokens > 0 {
			if !send(StreamChunk{Usage: &Usage{PromptTokens: e.PromptTokens, CompletionTokens: e.CompletionTokens}, Cached: true}) {
				return
			}
		}
		send(StreamChunk{Done: true, Cached: true})
	}()
	return ch
}

// pumpStream читает поток провайдера и передаёт фрагменты потребителю.
// Горутина закрывает chunks. По успешному завершению (без ошибки и отмены)
// вызывает onComplete с полным текстом — для записи в кэш.
func (c *LLMClient) pumpStream(ctx context.Context, stream *openai.ChatCompletionStream,
	chunks chan<- StreamChunk, onComplete func(content string, usage *Usage, finish string)) {
	// Закрытие stream рвёт HTTP-соединение; при отмене ctx оно уже
	// закрыто транспортом, повторный Close безопасен.
	defer close(chunks)
	defer stream.Close()

	var full strings.Builder
	var lastUsage *Usage
	finishReason := ""
	var split thinkSplitter
	sawReasoning := false

	// send доставляет фрагмент потребителю, но не зависает, если тот
	// отменил ctx и перестал читать.
	send := func(chunk StreamChunk) bool {
		select {
		case chunks <- chunk:
			return true
		case <-ctx.Done():
			return false
		}
	}

	// finish доставляет завершающий чанк. Пока ctx жив, потребитель
	// читает — ждём его. После отмены даём короткую отсрочку: если
	// потребитель ещё слушает, он получит причину завершения.
	finish := func(chunk StreamChunk) {
		if ctx.Err() == nil {
			chunks <- chunk
			return
		}
		select {
		case chunks <- chunk:
		case <-time.After(terminalGrace):
		}
	}

	for {
		part, err := stream.Recv()
		switch {
		case errors.Is(err, io.EOF):
			// Поток успешно завершён: ответ целиком можно кэшировать.
			if tail, r := split.Flush(); tail != "" || r != "" {
				sawReasoning = sawReasoning || r != ""
				full.WriteString(tail)
				if !send(StreamChunk{Content: tail, Reasoning: r}) {
					finish(StreamChunk{Done: true, Err: wrapError("stream", ctx.Err())})
					return
				}
			}
			if onComplete != nil && ctx.Err() == nil && full.Len() > 0 {
				onComplete(full.String(), lastUsage, finishReason)
			}
			end := StreamChunk{Done: true, FinishReason: finishReason}
			if strings.TrimSpace(full.String()) == "" && finishReason == "length" {
				end.Err = limitExhaustedError(sawReasoning)
			}
			finish(end)
			return
		case err != nil:
			// Ошибка чтения потока (сеть, API, отмена, обрыв).
			finish(StreamChunk{Done: true, Err: wrapError("stream", err)})
			return
		}

		// Статистика токенов (последний чанк при include_usage).
		if part.Usage != nil {
			lastUsage = &Usage{
				PromptTokens:     part.Usage.PromptTokens,
				CompletionTokens: part.Usage.CompletionTokens,
			}
			if !send(StreamChunk{Usage: lastUsage}) {
				finish(StreamChunk{Done: true, Err: wrapError("stream", ctx.Err())})
				return
			}
		}

		if len(part.Choices) > 0 && part.Choices[0].FinishReason != "" {
			finishReason = string(part.Choices[0].FinishReason)
		}
		if len(part.Choices) > 0 {
			delta := part.Choices[0].Delta
			content, inline := split.Feed(delta.Content)
			reasoning := delta.ReasoningContent + inline
			if content != "" || reasoning != "" {
				sawReasoning = sawReasoning || reasoning != ""
				full.WriteString(content)
				if !send(StreamChunk{Content: content, Reasoning: reasoning}) {
					finish(StreamChunk{Done: true, Err: wrapError("stream", ctx.Err())})
					return
				}
			}
		}
	}
}

// --- Метрики ---------------------------------------------------------------------

// observeRequest пишет длительность операции и класс ошибки в метрики:
// workplace_op_duration_seconds{op="llm.<op>"} и workplace_errors_total.
func observeRequest(op string, start time.Time, err error) {
	metrics.ObserveOp("llm."+op, time.Since(start))
	if err != nil {
		metrics.IncErrors("llm."+op, errorKind(err))
	}
}

// errorKind классифицирует ошибку запроса для метрики workplace_errors_total.
func errorKind(err error) string {
	switch {
	case errors.Is(err, ErrTimeout), errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, ErrNetwork):
		return "network"
	case errors.Is(err, context.Canceled):
		return "canceled"
	default:
		var apiErr *openai.APIError
		if errors.As(err, &apiErr) {
			return "api"
		}
		return "other"
	}
}

// --- Кэш -----------------------------------------------------------------------

// cacheKey строит ключ кэша из запроса: модель, системная инструкция,
// температура и лимит токенов учитываются — они меняют ответ.
func (c *LLMClient) cacheKey(messages []Message, opts ChatOptions) CacheKey {
	req := c.buildRequest(messages, opts)
	key := CacheKey{
		Messages:  messages,
		Model:     req.Model,
		MaxTokens: max(req.MaxTokens, req.MaxCompletionTokens),
		Endpoint:  c.config.Endpoint,
	}
	if opts.SystemPrompt != "" {
		key.SystemPrompt = opts.SystemPrompt
	} else {
		key.SystemPrompt = c.config.SystemPrompt
	}
	switch {
	case opts.Temperature != nil:
		key.Temperature = opts.Temperature
	case c.config.Temperature != nil:
		key.Temperature = c.config.Temperature
	}
	return key
}

func (c *LLMClient) cacheLookup(key CacheKey, opts ChatOptions) (*CacheEntry, bool) {
	if opts.NoCache || !c.cache.Enabled() {
		return nil, false
	}
	e, ok := c.cache.Lookup(key)
	if ok {
		c.emit(opts, Event{Kind: EventCacheHit, Model: key.Model, Tokens: e.TokensUsed})
	}
	return e, ok
}

func (c *LLMClient) cacheStore(key CacheKey, opts ChatOptions, e CacheEntry) {
	if !c.cache.Enabled() {
		return
	}
	e.Tags = opts.CacheTags
	if err := c.cache.Store(key, e); err != nil {
		c.emit(opts, Event{Kind: EventFailed, Op: "cache", Err: err})
	}
}

// emit рассылает событие: журнал, глобальный обработчик, обработчик запроса.
//
// Маскирование секретов выполняется в источнике: текст ошибки API может
// содержать ключи и токены (401 с эхом заголовков, URL с credentials), поэтому
// все получатели — FileLogger, глобальный handler и OnEvent конкретного
// запроса — получают уже замаскированную копию события.
func (c *LLMClient) emit(opts ChatOptions, ev Event) {
	ev = ev.Redacted()

	if c.logger != nil {
		c.logger.LogEvent(ev)
	}
	if c.handler != nil {
		c.handler(ev)
	}
	if opts.OnEvent != nil {
		opts.OnEvent(ev)
	}
}

// --- Повторы и запасная модель -------------------------------------------------------

// runInfo — как получен ответ: какая модель ответила и менялся ли запрос.
// Ответ запасной модели или ответ на обрезанный диалог нельзя класть в кэш
// под ключом исходного запроса.
type runInfo struct {
	Model     string
	Fallback  bool // ответила запасная модель
	Truncated bool // диалог был обрезан
}

// cacheable — ответ можно сохранять под ключом исходного запроса.
func (r runInfo) cacheable() bool { return !r.Fallback && !r.Truncated }

// runWithRetry выполняет запрос call с повторами:
//   - таймаут, сеть, 429 и 5xx — повтор с экспоненциальной задержкой
//     (initial, 2·initial … до max_delay), всего max_attempts попыток;
//   - 429 с Retry-After — ждём указанное сервером время;
//   - 400 «контекст слишком велик» — диалог обрезается и запрос повторяется;
//   - после исчерпания попыток (или если модель не найдена) — переход на
//     fallback_model.
//
// Возвращает ответ и сведения о том, как он получен (runInfo).
func runWithRetry[T any](ctx context.Context, c *LLMClient, op string, messages []Message, opts ChatOptions,
	call func(ctx context.Context, req openai.ChatCompletionRequest) (T, error)) (T, runInfo, error) {

	var zero T
	primary := opts.Model
	if primary == "" {
		primary = c.config.Model
	}
	models := []string{primary}
	if fb := strings.TrimSpace(c.config.FallbackModel); fb != "" && fb != primary {
		models = append(models, fb)
	}

	msgs := messages
	truncations := 0
	var lastErr error

	for mi, model := range models {
		attempt := 0
		for {
			attempt++
			meta := &respMeta{}
			callOpts := opts
			callOpts.Model = model
			req := c.buildRequest(msgs, callOpts)

			out, err := call(context.WithValue(ctx, metaKey{}, meta), req)
			if err == nil {
				return out, runInfo{Model: model, Fallback: mi > 0, Truncated: truncations > 0}, nil
			}
			lastErr = err

			// Отмену пользователем не повторяем и не журналируем как сбой.
			if ctx.Err() != nil {
				return zero, runInfo{Model: model, Fallback: mi > 0, Truncated: truncations > 0}, wrapError(op, err)
			}

			info := classify(err)

			// Контекст слишком велик: обрезаем и повторяем без счёта попытки.
			if info.ctxLength && truncations < maxTruncations {
				budget := truncationBudget(info, msgs, max(req.MaxTokens, req.MaxCompletionTokens))
				if cut, tokens, ok := truncateMessages(msgs, budget); ok {
					truncations++
					msgs = cut
					attempt--
					c.emit(opts, Event{Kind: EventTruncate, Op: op, Model: model, Tokens: tokens, Err: err})
					continue
				}
			}

			if info.retryable() && attempt < c.retry.MaxAttempts {
				delay := c.retry.backoff(attempt)
				kind := EventRetry
				if info.rateLimit {
					kind = EventRateLimit
					if ra := meta.get(); ra > 0 {
						delay = ra
					}
					if delay > maxRetryAfter {
						c.emit(opts, Event{Kind: EventFailed, Op: op, Model: model, Attempt: attempt, MaxAttempts: c.retry.MaxAttempts, Delay: delay, Err: err})
						return zero, runInfo{Model: model, Fallback: mi > 0, Truncated: truncations > 0}, fmt.Errorf("%w (сервер просит подождать %s)", wrapError(op, err), delay.Round(time.Second))
					}
				}
				c.emit(opts, Event{Kind: kind, Op: op, Model: model, Attempt: attempt, MaxAttempts: c.retry.MaxAttempts, Delay: delay, Err: err})
				if sErr := c.sleep(ctx, delay); sErr != nil {
					return zero, runInfo{Model: model, Fallback: mi > 0, Truncated: truncations > 0}, wrapError(op, sErr)
				}
				continue
			}

			// Основная модель не отвечает — пробуем запасную.
			if mi+1 < len(models) && (info.retryable() || info.modelAbsent) {
				c.emit(opts, Event{Kind: EventFallback, Op: op, Model: model, NextModel: models[mi+1], Attempt: attempt, MaxAttempts: c.retry.MaxAttempts, Err: err})
				break
			}

			c.emit(opts, Event{Kind: EventFailed, Op: op, Model: model, Attempt: attempt, MaxAttempts: c.retry.MaxAttempts, Err: err})
			wrapped := wrapError(op, err)
			if attempt > 1 {
				wrapped = fmt.Errorf("%w (попыток: %d)", wrapped, attempt)
			}
			return zero, runInfo{Model: model, Fallback: mi > 0, Truncated: truncations > 0}, wrapped
		}
	}
	return zero, runInfo{Model: models[len(models)-1], Fallback: len(models) > 1, Truncated: truncations > 0}, wrapError(op, lastErr)
}

// truncationBudget — во сколько токенов надо уложить диалог после ошибки
// «контекст слишком велик».
func truncationBudget(info errInfo, msgs []Message, maxTokens int) int {
	if info.ctxLimit > 0 {
		reserve := maxTokens
		if reserve <= 0 {
			reserve = info.ctxLimit / 8
		}
		// Оценка токенов приближённая — берём 85 % окна.
		return (info.ctxLimit - reserve) * 85 / 100
	}
	return EstimateMessagesTokens(msgs) / 2
}

// buildRequest — общий конструктор запроса для Chat, Stream и ChatWithTools:
// сообщения (включая tool-роли и вызовы инструментов) + список инструментов.
func (c *LLMClient) buildRequest(messages []Message, opts ChatOptions) openai.ChatCompletionRequest {
	msgs := make([]openai.ChatCompletionMessage, 0, len(messages)+1)

	// Системная инструкция добавляется первой, если задана (опции важнее конфига).
	systemPrompt := opts.SystemPrompt
	if systemPrompt == "" {
		systemPrompt = c.config.SystemPrompt
	}
	if systemPrompt != "" {
		msgs = append(msgs, openai.ChatCompletionMessage{
			Role:    openai.ChatMessageRoleSystem,
			Content: systemPrompt,
		})
	}

	for _, m := range messages {
		om := openai.ChatCompletionMessage{
			Role:    toOpenAIRole(m.Role),
			Content: m.Content,
		}
		// Поля Function Calling: результат инструмента и вызовы ассистента.
		if m.ToolCallID != "" {
			om.ToolCallID = m.ToolCallID
		}
		for _, tc := range m.ToolCalls {
			args, err := json.Marshal(tc.Arguments)
			if err != nil || len(args) == 0 {
				args = []byte("{}") // wire-формат требует строку JSON
			}
			om.ToolCalls = append(om.ToolCalls, openai.ToolCall{
				ID:   tc.ID,
				Type: openai.ToolTypeFunction,
				Function: openai.FunctionCall{
					Name:      tc.Name,
					Arguments: string(args), // аргументы — JSON-строка
				},
			})
		}
		msgs = append(msgs, om)
	}

	// Модель из опций имеет приоритет над конфигурацией.
	model := opts.Model
	if model == "" {
		model = c.config.Model
	}

	req := openai.ChatCompletionRequest{
		Model:    model,
		Messages: msgs,
	}

	// Инструменты Function Calling (ChatWithTools).
	if len(opts.Tools) > 0 {
		req.Tools = make([]openai.Tool, 0, len(opts.Tools))
		for _, t := range opts.Tools {
			params, err := json.Marshal(t.Parameters)
			if err != nil || string(params) == "null" {
				params = []byte(`{"type": "object"}`) // схема по умолчанию: любой объект
			}
			req.Tools = append(req.Tools, openai.Tool{
				Type: openai.ToolTypeFunction,
				Function: &openai.FunctionDefinition{
					Name:        t.Name,
					Description: t.Description,
					Parameters:  json.RawMessage(params),
				},
			})
		}
	}

	switch {
	case opts.Temperature != nil:
		req.Temperature = *opts.Temperature
	case c.config.Temperature != nil:
		req.Temperature = *c.config.Temperature
	}
	limit := 0
	switch {
	case opts.MaxTokens > 0:
		limit = opts.MaxTokens
	case c.config.MaxTokens > 0:
		limit = c.config.MaxTokens
	}
	if isOpenAIReasoningModel(model) {
		req.MaxCompletionTokens = limit // o-серия не принимает max_tokens
	} else {
		req.MaxTokens = limit
	}

	return req
}

// toOpenAIRole преобразует строковую роль в константу go-openai.
// В go-openai роли — нетипизированные строковые константы,
// поэтому возвращаемый тип — string.
func toOpenAIRole(role string) string {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "system":
		return openai.ChatMessageRoleSystem
	case "assistant":
		return openai.ChatMessageRoleAssistant
	case "tool":
		return openai.ChatMessageRoleTool
	default:
		return openai.ChatMessageRoleUser
	}
}

// wrapError классифицирует ошибку и оборачивает её с контекстом операции.
func wrapError(op string, err error) error {
	if err == nil {
		return nil
	}

	// Таймаут: от контекста или от сетевого слоя.
	if errors.Is(err, context.DeadlineExceeded) || isTimeout(err) {
		return fmt.Errorf("%s: %w (%v)", op, ErrTimeout, err)
	}

	// Явная отмена контекста. %w сохраняет цепочку: агент распознаёт
	// отмену через errors.Is(err, context.Canceled) → UserCancelledError.
	if errors.Is(err, context.Canceled) {
		return fmt.Errorf("%s: запрос отменён: %w", op, err)
	}

	// Ошибка самого API (неверный ключ, лимиты и т.п.).
	var apiErr *openai.APIError
	if errors.As(err, &apiErr) {
		// Code — any: бывает строкой, числом или отсутствует.
		if apiErr.Code == nil {
			return fmt.Errorf("%s: ошибка API (HTTP %d): %s", op, apiErr.HTTPStatusCode, apiErr.Message)
		}
		return fmt.Errorf("%s: ошибка API [%v]: %s", op, apiErr.Code, apiErr.Message)
	}

	// Сетевые ошибки (соединение отклонено, DNS и т.п.).
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return fmt.Errorf("%s: %w (%v)", op, ErrNetwork, err)
	}

	return fmt.Errorf("%s: %w", op, err)
}

// isTimeout проверяет, является ли ошибка сетевой таймаут-ошибкой.
func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// isOpenAIReasoningModel — модели o1/o3/o4 OpenAI: лимит ответа задаётся
// параметром max_completion_tokens, а не max_tokens.
func isOpenAIReasoningModel(model string) bool {
	return strings.HasPrefix(model, "o1") || strings.HasPrefix(model, "o3") || strings.HasPrefix(model, "o4")
}
