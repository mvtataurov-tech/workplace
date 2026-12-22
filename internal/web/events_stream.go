// GET /api/events — SSE-поток push-событий сессии (смена этапов, обновления
// задач, строки сборки). Клиент переподключается сам; состояние всегда можно
// перечитать через REST.
package web

import (
	"fmt"
	"net/http"
	"time"
)

// handleEvents — SSE-поток событий для текущей сессии (плюс события без
// привязки к сессии).
func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "стриминг не поддерживается")
		return
	}

	sid := sessionCtxID(r)
	ch, unsub := s.hub.Subscribe(func(ev Event) bool {
		return ev.SessionID == "" || ev.SessionID == sid
	})
	defer unsub()

	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	// Приветственный комментарий: соединение установлено.
	if _, err := fmt.Fprint(w, ": connected\n\n"); err != nil {
		return
	}
	flusher.Flush()

	ping := time.NewTicker(heartbeatInterval)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return // клиент отключился
		case <-ping.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case ev, open := <-ch:
			if !open {
				return
			}
			if !sse(w, flusher, ev.Type, ev.Data) {
				return
			}
		}
	}
}
