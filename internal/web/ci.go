// REST API генерации CI/CD: POST /api/ci/generate — рендер и запись
// .github/workflows/ci.yml (app.CICDGenerator), опциональный git-коммит.
package web

import (
	"net/http"

	"github.com/mvtataurov-tech/workplace/internal/app"
)

type ciStepDTO struct {
	Name string `json:"name"`
	Run  string `json:"run"`
}

type ciGenerateRequest struct {
	Name      string      `json:"name"`
	Triggers  []string    `json:"triggers"`
	GoVersion string      `json:"go_version"`
	Steps     []ciStepDTO `json:"steps"`
	Commit    bool        `json:"commit"`
}

// handleCIGenerate — POST /api/ci/generate. Пустой список шагов —
// конфигурация по умолчанию (DefaultCIConfig: setup-go, build, test).
func (s *Server) handleCIGenerate(w http.ResponseWriter, r *http.Request) {
	if s.ci == nil {
		writeError(w, http.StatusNotImplemented, "CI-генератор не настроен")
		return
	}
	var req ciGenerateRequest
	if !decodeJSON(w, r, &req) {
		return
	}

	cfg := app.DefaultCIConfig()
	if len(req.Steps) > 0 {
		if req.Name != "" {
			cfg.Name = req.Name
		}
		if len(req.Triggers) > 0 {
			cfg.Triggers = req.Triggers
		}
		if req.GoVersion != "" {
			cfg.GoVersion = req.GoVersion
		}
		cfg.Steps = make([]app.CIStep, 0, len(req.Steps))
		for _, st := range req.Steps {
			cfg.Steps = append(cfg.Steps, app.CIStep{Name: st.Name, Run: st.Run})
		}
	}

	path, err := s.ci.Generate(cfg, req.Commit)
	if err != nil && path == "" {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	resp := map[string]any{"ok": true, "path": path}
	if err != nil {
		// Файл записан, но коммит не удался — предупреждение.
		resp["warnings"] = []string{err.Error()}
	}
	s.hub.Publish(Event{Type: "ci_generated", Data: map[string]any{"path": path}})
	writeJSON(w, http.StatusOK, resp)
}
