package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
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
// Закрытие соединения клиентом (кнопка «Стоп», AbortController) отменяет
// контекст запроса: HTTP-соединение к LLM закрывается. Уже полученный
// текст остаётся в истории.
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
	s.history = append(s.history, llm.Message{Role: "user", Content: text})
	s.persistLocked() // вопрос сохраняется сразу: он переживёт и падение сервера
	history := append([]llm.Message(nil), s.history...)
	provider, cfg := s.provider, s.cfg
	s.busy = true
	s.mu.Unlock()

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
	ctx := r.Context()
	tokens, exact := 0, false

	if !sse(w, flusher, "start", map[string]any{"model": cfg.Model, "maxTokens": cfg.MaxTokens}) {
		return
	}

	chunks, err := provider.Stream(ctx, history, llm.ChatOptions{MaxTokens: cfg.MaxTokens, StreamUsage: cfg.StreamUsage})
	if err != nil {
		sse(w, flusher, "error", map[string]any{"message": err.Error(), "tokens": 0})
		return
	}

	ping := time.NewTicker(heartbeatInterval)
	defer ping.Stop()

	for {
		select {
		case <-ctx.Done():
			return // клиент отключился или нажал «Стоп»

		case <-ping.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()

		case c, open := <-chunks:
			if !open { // поток закрыт без завершающего чанка
				sse(w, flusher, "done", doneEvent(tokens, exact, started))
				return
			}
			if c.Err != nil {
				sse(w, flusher, "error", map[string]any{"message": c.Err.Error(), "tokens": tokens})
				return
			}
			if c.Usage != nil && c.Usage.CompletionTokens > 0 {
				tokens, exact = c.Usage.CompletionTokens, true
				if !sse(w, flusher, "usage", map[string]int{"completionTokens": tokens}) {
					return
				}
			}
			if c.Content != "" {
				reply.WriteString(c.Content)
				if !exact {
					tokens++ // один фрагмент потока ≈ один токен
				}
				if !sse(w, flusher, "token", map[string]string{"t": c.Content}) {
					return
				}
			}
			if c.Done {
				sse(w, flusher, "done", doneEvent(tokens, exact, started))
				return
			}
		}
	}
}

func doneEvent(tokens int, exact bool, started time.Time) map[string]any {
	return map[string]any{"tokens": tokens, "exact": exact, "ms": time.Since(started).Milliseconds()}
}
