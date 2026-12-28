// REST API автообновления (вызов из UI):
//
//	GET  /api/v1/updater/check — есть ли новый релиз GitHub
//	POST /api/v1/updater/apply — скачать, проверить подпись и заменить бинарник
//
// После успешного apply требуется перезапуск приложения. При старте новая
// версия подтверждает инициализацию (updater.ConfirmStartup); если она
// падает до подтверждения, следующий запуск откатывает .old.
package web

import "net/http"

// registerUpdaterRoutes регистрирует маршруты автообновления (вызывается
// из New). Как и у проектов, при nil-сервисе обработчики отвечают 501.
func (s *Server) registerUpdaterRoutes() {
	s.route("GET", "/api/v1/updater/check", s.handleUpdaterCheck)
	s.route("POST", "/api/v1/updater/apply", s.handleUpdaterApply)
}

// handleUpdaterCheck — GET /api/v1/updater/check.
func (s *Server) handleUpdaterCheck(w http.ResponseWriter, _ *http.Request) {
	if s.updater == nil {
		writeError(w, http.StatusNotImplemented, "автообновление не настроено")
		return
	}
	rel, err := s.updater.CheckForUpdate(s.updater.CurrentVersion())
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"update_available": rel != nil,
		"current_version":  s.updater.CurrentVersion(),
		"release":          rel,
	})
}

// handleUpdaterApply — POST /api/v1/updater/apply.
func (s *Server) handleUpdaterApply(w http.ResponseWriter, _ *http.Request) {
	if s.updater == nil {
		writeError(w, http.StatusNotImplemented, "автообновление не настроено")
		return
	}
	// Релиз перечитывается с GitHub, а не принимается от клиента:
	// исключаем подмену URL ассетов и устаревшие данные проверки.
	rel, err := s.updater.CheckForUpdate(s.updater.CurrentVersion())
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	if rel == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": true, "updated": false, "current_version": s.updater.CurrentVersion(),
		})
		return
	}
	if err := s.updater.ApplyUpdate(rel); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.hub.Publish(Event{Type: "update_applied", Data: map[string]any{"version": rel.Version()}})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "updated": true, "version": rel.Version(), "restart_required": true,
	})
}
