// REST API этапов жизненного цикла: список этапов со статусами и
// утверждение этапа (POST /api/stages/{id}/approve). Источник состояния —
// StageManager из app-слоя; если он не подключён, состояние ведётся в
// SessionManager (standalone-режим).
package web

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/mvtataurov-tech/workplace/internal/app"
	"github.com/mvtataurov-tech/workplace/internal/domain"
)

type stageDTO struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}

// handleStagesPrefix разбирает /api/stages/...: список этапов и утверждение.
func (s *Server) handleStagesPrefix(w http.ResponseWriter, r *http.Request) {
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/stages/"), "/")
	if rest == "" {
		s.handleStagesList(w, r)
		return
	}
	parts := strings.Split(rest, "/")
	if len(parts) == 2 && parts[1] == "approve" {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "метод не поддерживается")
			return
		}
		s.handleStageApprove(w, r, parts[0])
		return
	}
	writeError(w, http.StatusNotFound, "не найдено")
}

// handleStagesList — GET /api/stages: текущий этап и статусы всех этапов.
func (s *Server) handleStagesList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "метод не поддерживается")
		return
	}

	var current domain.Stage
	statuses := make(map[domain.Stage]domain.Status, len(domain.AllStages))
	if s.stages != nil {
		current = s.stages.GetCurrentStage()
		st := s.stages.Statuses() // порядок — AllStages
		for i, stage := range domain.AllStages {
			statuses[stage] = st[i]
		}
	} else {
		sess, _ := s.sessions.Snapshot(sessionCtxID(r))
		current = sess.CurrentStage
		statuses = sess.StageStatuses
	}

	list := make([]stageDTO, 0, len(domain.AllStages))
	for _, stage := range domain.AllStages {
		status := statuses[stage]
		if status == "" {
			status = domain.Draft
		}
		list = append(list, stageDTO{ID: string(stage), Status: string(status)})
	}

	payload := map[string]any{"current": current, "stages": list}
	if s.stages != nil {
		if lv := s.stages.LastValidation(); lv != nil {
			payload["last_validation"] = lv
		}
	}
	writeJSON(w, http.StatusOK, payload)
}

// handleStageApprove — POST /api/stages/{id}/approve. Тело опционально:
// {"status": "approved"|"review"} (по умолчанию approved). При провале
// ИИ-валидации этапа — 422 с вердиктом валидатора.
func (s *Server) handleStageApprove(w http.ResponseWriter, r *http.Request, id string) {
	var req struct {
		Status string `json:"status"`
	}
	if r.Body != nil {
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "некорректный JSON: "+err.Error())
			return
		}
	}

	stage, err := domain.ParseStage(id)
	if err != nil {
		writeError(w, http.StatusNotFound, "неизвестный этап "+id)
		return
	}
	status := domain.Approved
	if req.Status != "" {
		parsed := domain.Status(strings.ToLower(strings.TrimSpace(req.Status)))
		if !domain.IsValidStatus(parsed) {
			writeError(w, http.StatusBadRequest, "неизвестный статус "+req.Status)
			return
		}
		status = parsed
	}

	sid := sessionCtxID(r)
	if s.stages != nil {
		if terr := s.stages.Transition(stage, status); terr != nil {
			var vf *app.ValidationFailedError
			switch {
			case errors.As(terr, &vf):
				writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
					"error":      "этап не прошёл ИИ-валидацию",
					"validation": vf.Result,
				})
			default:
				writeError(w, http.StatusInternalServerError, terr.Error())
			}
			return
		}
	} else {
		// Standalone-режим: состояние живёт в сессии.
		sess, _ := s.sessions.Snapshot(sid)
		s.sessions.SetStageStatus(sid, stage, status)
		if status == domain.Approved && sess.CurrentStage == stage {
			if nxt := nextStage(stage); nxt != "" {
				s.sessions.SetCurrentStage(sid, nxt)
			}
		}
	}

	s.hub.Publish(Event{
		Type:      "stage_changed",
		SessionID: sid,
		Data:      map[string]any{"stage": string(stage), "status": string(status)},
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "stage": string(stage), "status": string(status)})
}

// nextStage — следующий этап в AllStages ("" — последний).
func nextStage(s domain.Stage) domain.Stage {
	for i, st := range domain.AllStages {
		if st == s && i+1 < len(domain.AllStages) {
			return domain.AllStages[i+1]
		}
	}
	return ""
}
