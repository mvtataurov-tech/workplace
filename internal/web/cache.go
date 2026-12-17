package web

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// Команды чата, обрабатываемые сервером без обращения к LLM.
const (
	cmdCacheStats = "/cache-stats"
	cmdClearCache = "/clear-cache"
)

// currentCache возвращает кэш действующего провайдера (nil — кэша нет).
func (s *Server) currentCache() *llm.Cache {
	s.mu.Lock()
	defer s.mu.Unlock()
	return llm.CacheOf(s.provider)
}

type cacheStatsDTO struct {
	Enabled     bool    `json:"enabled"`
	Hits        int     `json:"hits"`
	Misses      int     `json:"misses"`
	HitRatio    float64 `json:"hitRatio"`
	TokensSaved int     `json:"tokensSaved"`
	Entries     int     `json:"entries"`
	SizeBytes   int64   `json:"sizeBytes"`
	MaxBytes    int64   `json:"maxBytes"`
	TTLSeconds  int64   `json:"ttlSeconds"`
	Summary     string  `json:"summary"`
}

func newCacheStatsDTO(st llm.CacheStats) cacheStatsDTO {
	return cacheStatsDTO{
		Enabled: st.Enabled, Hits: st.Hits, Misses: st.Misses, HitRatio: st.HitRatio(),
		TokensSaved: st.TokensSaved, Entries: st.Entries, SizeBytes: st.SizeBytes,
		MaxBytes: st.MaxSize, TTLSeconds: int64(st.TTL.Seconds()), Summary: st.String(),
	}
}

// handleCacheStats — GET /api/cache/stats: статистика кэша ответов LLM.
func (s *Server) handleCacheStats(w http.ResponseWriter, _ *http.Request) {
	cache := s.currentCache()
	if cache == nil {
		writeJSON(w, http.StatusOK, map[string]any{"available": false})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"available": true, "stats": newCacheStatsDTO(cache.Stats())})
}

// handleCacheClear — POST /api/cache/clear: очистка кэша.
func (s *Server) handleCacheClear(w http.ResponseWriter, _ *http.Request) {
	cache := s.currentCache()
	if cache == nil {
		writeError(w, http.StatusNotFound, "кэш LLM не подключён")
		return
	}
	n, err := cache.Clear()
	if err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("кэш очищен не полностью (удалено: %d): %v", n, err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "removed": n})
}

// chatCommand распознаёт серверные команды чата.
func chatCommand(text string) (string, bool) {
	switch c := strings.ToLower(strings.TrimSpace(text)); c {
	case cmdCacheStats, cmdClearCache:
		return c, true
	}
	return "", false
}

// runChatCommand выполняет команду и возвращает текст ответа.
func (s *Server) runChatCommand(cmd string) string {
	cache := s.currentCache()
	if cache == nil {
		return "Кэш LLM не подключён"
	}
	if cmd == cmdClearCache {
		n, err := cache.Clear()
		if err != nil {
			return fmt.Sprintf("Кэш очищен не полностью (удалено записей: %d): %v", n, err)
		}
		return fmt.Sprintf("Кэш LLM очищен (удалено записей: %d)", n)
	}
	return cache.Stats().String()
}
