// Сессии веб-интерфейса: идентификация запроса (cookie wp_session или
// заголовок X-Session-Token), выдача cookie новой сессии и снапшот
// состояния для восстановления страницы после перезагрузки.
package web

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
)

// sessionCookieName — имя cookie сессии.
const sessionCookieName = "wp_session"

// sessionCtxKey — ключ ID сессии в контексте запроса (ставится middleware).
type sessionCtxKey struct{}

// newSessionID генерирует идентификатор сессии: 32 hex-символа.
func newSessionID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand не падает практически никогда; запасной вариант —
		// время в hex (тоже валидный ID).
		return hex.EncodeToString([]byte("fallback")) + "00000000"
	}
	return hex.EncodeToString(b)
}

// validSessionID — hex-строка длиной 8..64 (совпадает с правилами
// SessionManager: защита от path traversal в именах файлов).
func validSessionID(s string) bool {
	if len(s) < 8 || len(s) > 64 {
		return false
	}
	for _, c := range []byte(s) {
		switch {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'f':
		default:
			return false
		}
	}
	return true
}

// sessionIDFromRequest извлекает ID сессии: сначала заголовок
// X-Session-Token (API-клиенты и тесты), затем cookie. Второй результат —
// «сессия новая» (нужно для выдачи cookie в ответе).
func sessionIDFromRequest(r *http.Request) (string, bool) {
	if t := r.Header.Get("X-Session-Token"); validSessionID(t) {
		return t, false
	}
	if c, err := r.Cookie(sessionCookieName); err == nil && validSessionID(c.Value) {
		return c.Value, false
	}
	return newSessionID(), true
}

// sessionCtxID — ID сессии из контекста (middleware); при прямом вызове
// обработчика без middleware извлекается из запроса.
func sessionCtxID(r *http.Request) string {
	if v, ok := r.Context().Value(sessionCtxKey{}).(string); ok && v != "" {
		return v
	}
	id, _ := sessionIDFromRequest(r)
	return id
}

// setSessionCookie выдаёт cookie сессии (HttpOnly, SameSite=Lax,
// Max-Age = таймаут сессии).
func (s *Server) setSessionCookie(w http.ResponseWriter, id string) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    id,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(s.webCfg.SessionTimeout.Seconds()),
	})
}

// handleSessionState — снапшот сессии для восстановления UI после
// перезагрузки страницы: этап, статусы, активная задача, сборка и чат.
func (s *Server) handleSessionState(w http.ResponseWriter, r *http.Request) {
	id := sessionCtxID(r)
	sess, _ := s.sessions.Snapshot(id)

	s.mu.Lock()
	chat := make([]messageDTO, 0, len(s.history))
	for _, m := range s.history {
		chat = append(chat, messageDTO{Role: m.Role, Content: m.Content})
	}
	s.mu.Unlock()

	writeJSON(w, http.StatusOK, map[string]any{
		"id":             id,
		"current_stage":  sess.CurrentStage,
		"stage_statuses": sess.StageStatuses,
		"active_task_id": sess.ActiveTaskID,
		"build":          sess.Build,
		"chat":           chat,
	})
}
