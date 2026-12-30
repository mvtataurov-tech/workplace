package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// maxMessageRunes — максимальная длина сообщения пользователя.
const maxMessageRunes = 100_000

// heartbeatInterval — период SSE-комментариев, чтобы прокси не рвали
// соединение, пока модель «думает».
const heartbeatInterval = 15 * time.Second

type chatRequest struct {
	Message string `json:"message"`
	// Retry повторяет последний вопрос: он и всё после него убираются из
	// истории, Message игнорируется.
	Retry bool `json:"retry"`
}

// sse пишет одно SSE-событие и сбрасывает буфер. false — клиент ушёл.
func sse(w http.ResponseWriter, f http.Flusher, event string, data any) bool {
	payload, err := json.Marshal(data)
	if err != nil {
		return false
	}
	if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, payload); err != nil {
		return false
	}
	f.Flush()
	return true
}

// handleChat запускает запрос к LLM и отдаёт ответ потоком SSE:
//
//	start  {model, maxTokens}
//	token  {t}                 — фрагмент текста (≈ один токен)
//	usage  {completionTokens}  — точное число токенов (если сервер прислал)
//	done   {tokens, exact, ms}
//	error  {message, tokens}
//
// Отмена: закрытие соединения клиентом (AbortController) ИЛИ явный
// POST /api/chat/cancel — оба отменяют контекст запроса: HTTP-соединение
// к LLM закрывается. Уже полученный текст остаётся в истории.
//
// Серверные команды (/cache-stats, /clear-cache, /generate <story_id>)
// отвечают тем же потоком и в историю чата не попадают.
func (s *Server) handleChat(w http.ResponseWriter, r *http.Request) {
	var req chatRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "стриминг не поддерживается")
		return
	}

	s.mu.Lock()
	if s.busy {
		s.mu.Unlock()
		writeError(w, http.StatusConflict, "предыдущий ответ ещё генерируется")
		return
	}
	if req.Retry {
		idx := -1
		for i := len(s.history) - 1; i >= 0; i-- {
			if s.history[i].Role == "user" {
				idx = i
				break
			}
		}
		if idx < 0 {
			s.mu.Unlock()
			writeError(w, http.StatusBadRequest, "нечего повторять")
			return
		}
		req.Message = s.history[idx].Content
		s.history = s.history[:idx]
	}
	text := strings.TrimSpace(req.Message)
	if text == "" {
		s.mu.Unlock()
		writeError(w, http.StatusBadRequest, "пустое сообщение")
		return
	}
	if len([]rune(text)) > maxMessageRunes {
		s.mu.Unlock()
		writeError(w, http.StatusRequestEntityTooLarge, "слишком длинное сообщение")
		return
	}
	if cmd, ok := chatCommand(text); ok && !req.Retry {
		s.mu.Unlock()
		s.serveChatCommand(w, flusher, cmd)
		return
	}
	// «/generate <story_id>»: двухэтапная генерация в staging-зону; ответ
	// идёт тем же SSE-потоком, а событие code_ready открывает панель Review.
	if story, ok := codeGenerateCommand(text); ok && !req.Retry {
		s.mu.Unlock()
		if s.code == nil {
			writeError(w, http.StatusNotImplemented, "генератор кода не подключён")
			return
		}
		s.serveCodeGenerateCommand(w, flusher, r, story)
		return
	}

	// Контекст запроса с явной отменой (POST /api/chat/cancel).
	ctx, cancelCtx := context.WithCancel(r.Context())
	s.chatCancel = cancelCtx
	s.history = append(s.history, llm.Message{Role: "user", Content: text})
	s.persistLocked() // вопрос сохраняется сразу: он переживёт и падение сервера
	history := append([]llm.Message(nil), s.history...)
	provider, cfg := s.provider, s.effectiveLocked()
	s.busy = true
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		s.chatCancel = nil
		s.mu.Unlock()
	}()

	var reply strings.Builder
	// Что бы ни случилось, фиксируем полученную часть ответа и снимаем busy.
	defer func() {
		s.mu.Lock()
		if reply.Len() > 0 {
			s.history = append(s.history, llm.Message{Role: "assistant", Content: reply.String()})
		}
		s.busy = false
		s.persistLocked()
		s.mu.Unlock()
	}()

	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	started := time.Now()
	tokens, exact := 0, false

	// События клиента (повтор, лимит, обрезка, fallback) приходят из горутин
	// запроса: запись в ответ сериализуем и прекращаем по выходу из обработчика.
	var wmu sync.Mutex
	closed := false
	send := func(event string, data any) bool {
		wmu.Lock()
		defer wmu.Unlock()
		return !closed && sse(w, flusher, event, data)
	}
	defer func() { wmu.Lock(); closed = true; wmu.Unlock() }()

	if !send("start", map[string]any{"model": cfg.Model, "maxTokens": cfg.MaxTokens}) {
		return
	}

	chunks, err := provider.Stream(ctx, history, llm.ChatOptions{
		MaxTokens:   cfg.MaxTokens,
		StreamUsage: cfg.StreamUsage,
		NoCache:     req.Retry, // повтор нужен ради нового ответа
		OnEvent: func(e llm.Event) {
			if e.Kind == llm.EventCacheHit {
				return // о попадании в кэш сообщает чанк Cached, иначе статус дублируется
			}
			send("status", map[string]any{"kind": string(e.Kind), "message": e.Message(), "delayMs": e.Delay.Milliseconds()})
		},
	})
	if err != nil {
		send("error", map[string]any{"message": err.Error(), "tokens": 0})
		return
	}

	cachedSent := false
	ping := time.NewTicker(heartbeatInterval)
	defer ping.Stop()

	for {
		select {
		case <-ctx.Done():
			return // клиент отключился или нажал «Стоп» (chat/cancel)

		case <-ping.C:
			wmu.Lock()
			_, err := fmt.Fprint(w, ": ping\n\n")
			if err == nil {
				flusher.Flush()
			}
			wmu.Unlock()
			if err != nil {
				return
			}

		case c, open := <-chunks:
			if !open { // поток закрыт без завершающего чанка
				send("done", doneEvent(tokens, exact, started))
				return
			}
			if c.Err != nil {
				send("error", map[string]any{"message": c.Err.Error(), "tokens": tokens})
				return
			}
			if c.Usage != nil && c.Usage.CompletionTokens > 0 {
				tokens, exact = c.Usage.CompletionTokens, true
				if !send("usage", map[string]int{"completionTokens": tokens}) {
					return
				}
			}
			if c.Cached && !cachedSent {
				cachedSent = true
				send("status", map[string]any{"kind": "cache_hit", "message": "ответ из кэша"})
			}
			if c.Reasoning != "" {
				// Рассуждения только показываются; в историю модели они не попадают.
				if !send("reasoning", map[string]string{"t": c.Reasoning}) {
					return
				}
			}
			if c.Content != "" {
				reply.WriteString(c.Content)
				if !exact {
					tokens++ // один фрагмент потока ≈ один токен
				}
				if !send("token", map[string]string{"t": c.Content}) {
					return
				}
			}
			if c.Done {
				ev := doneEvent(tokens, exact, started)
				ev["finish"] = c.FinishReason
				send("done", ev)
				return
			}
		}
	}
}

func doneEvent(tokens int, exact bool, started time.Time) map[string]any {
	return map[string]any{"tokens": tokens, "exact": exact, "ms": time.Since(started).Milliseconds()}
}

// handleChatCancel — POST /api/chat/cancel: явная отмена активного ответа LLM
// (помимо abort'а соединения клиентом).
func (s *Server) handleChatCancel(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	cancel := s.chatCancel
	s.mu.Unlock()
	if cancel == nil {
		writeError(w, http.StatusConflict, "нечего отменять: ответ не генерируется")
		return
	}
	cancel()
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// serveChatCommand отвечает на /cache-stats и /clear-cache тем же SSE-потоком,
// что и обычный ответ; в историю чата команда и ответ не попадают.
func (s *Server) serveChatCommand(w http.ResponseWriter, f http.Flusher, cmd string) {
	started := time.Now()
	text := s.runChatCommand(cmd)

	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	s.mu.Lock()
	model, maxTokens := s.effectiveLocked().Model, s.cfg.MaxTokens
	s.mu.Unlock()
	if !sse(w, f, "start", map[string]any{"model": model, "maxTokens": maxTokens, "command": cmd}) {
		return
	}
	if !sse(w, f, "token", map[string]string{"t": text}) {
		return
	}
	sse(w, f, "done", doneEvent(0, true, started))
}
