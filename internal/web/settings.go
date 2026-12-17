package web

import (
	"net/http"
	"strings"
	"time"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// testTimeout — предел проверки соединения из окна настроек.
const testTimeout = 15 * time.Second

// settingsDTO — настройки в обе стороны. Ключ API наружу не отдаётся:
// только признак apiKeySet; пустой apiKey при сохранении значит «не менять».
type settingsDTO struct {
	Endpoint       string   `json:"endpoint"`
	Model          string   `json:"model"`
	APIKey         string   `json:"apiKey,omitempty"`      // только вход
	ClearAPIKey    bool     `json:"clearApiKey,omitempty"` // только вход
	MaxTokens      int      `json:"maxTokens"`
	TimeoutSeconds int      `json:"timeoutSeconds"`
	Temperature    *float32 `json:"temperature"`
	SystemPrompt   string   `json:"systemPrompt"`
	StreamUsage    bool     `json:"streamUsage"`

	// Только выход.
	APIKeySet    bool     `json:"apiKeySet"`
	EnvOverrides []string `json:"envOverrides"` // поля, заданные окружением
	ConfigPath   string   `json:"configPath"`
}

func toDTO(cfg llm.Config, path string) settingsDTO {
	cfg = cfg.WithDefaults()
	over := llm.EnvOverrides()
	if over == nil {
		over = []string{}
	}
	return settingsDTO{
		Endpoint:       cfg.Endpoint,
		Model:          cfg.Model,
		MaxTokens:      cfg.MaxTokens,
		TimeoutSeconds: int(cfg.Timeout / time.Second),
		Temperature:    cfg.Temperature,
		SystemPrompt:   cfg.SystemPrompt,
		StreamUsage:    cfg.StreamUsage,
		APIKeySet:      cfg.APIKey != "",
		EnvOverrides:   over,
		ConfigPath:     path,
	}
}

func (s *Server) handleGetSettings(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	writeJSON(w, http.StatusOK, toDTO(s.cfg, s.opts.ConfigPath))
}

// apply накладывает запрос на конфиг. Поля, заданные окружением, пропускаются:
// окружение всё равно перекроет файл, а значения из него не должны попасть на диск.
func apply(base llm.Config, in settingsDTO, skip map[string]bool) llm.Config {
	set := func(name string, f func()) {
		if !skip[name] {
			f()
		}
	}
	set("endpoint", func() { base.Endpoint = strings.TrimSpace(in.Endpoint) })
	set("model", func() { base.Model = strings.TrimSpace(in.Model) })
	set("maxTokens", func() { base.MaxTokens = in.MaxTokens })
	set("streamUsage", func() { base.StreamUsage = in.StreamUsage })
	set("apiKey", func() {
		switch {
		case in.ClearAPIKey:
			base.APIKey = ""
		case in.APIKey != "":
			base.APIKey = in.APIKey
		}
	})
	base.Timeout = 0 // пересчитается из TimeoutSeconds
	base.TimeoutSeconds = in.TimeoutSeconds
	base.Temperature = in.Temperature
	base.SystemPrompt = in.SystemPrompt
	return base
}

func envSkip() map[string]bool {
	m := map[string]bool{}
	for _, f := range llm.EnvOverrides() {
		m[f] = true
	}
	return m
}

// handlePutSettings проверяет, сохраняет в файл и применяет настройки
// без перезапуска. Во время стриминга нельзя: запрос уже использует
// прежнего провайдера.
func (s *Server) handlePutSettings(w http.ResponseWriter, r *http.Request) {
	var in settingsDTO
	if !decodeJSON(w, r, &in) {
		return
	}
	if s.opts.ConfigPath == "" {
		writeError(w, http.StatusInternalServerError, "не задан файл настроек")
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.busy {
		writeError(w, http.StatusConflict, "нельзя менять настройки во время ответа AI")
		return
	}

	fileCfg, err := llm.ReadFileConfig(s.opts.ConfigPath)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	updated := apply(fileCfg, in, envSkip())
	if err := updated.Validate(); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if err := llm.SaveConfig(s.opts.ConfigPath, updated); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	cfg, err := llm.LoadConfig(s.opts.ConfigPath)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	s.cfg = cfg
	s.provider = s.opts.NewProvider(cfg)
	writeJSON(w, http.StatusOK, toDTO(cfg, s.opts.ConfigPath))
}

// handleTestSettings проверяет соединение с введёнными (ещё не сохранёнными)
// настройками коротким запросом на один токен.
func (s *Server) handleTestSettings(w http.ResponseWriter, r *http.Request) {
	var in settingsDTO
	if !decodeJSON(w, r, &in) {
		return
	}

	s.mu.Lock()
	cfg := apply(s.cfg, in, nil) // проверяем ровно то, что введено
	factory := s.opts.NewProvider
	s.mu.Unlock()

	if err := cfg.Validate(); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	cfg = cfg.WithDefaults()

	ctx, cancel := withTimeout(r.Context())
	defer cancel()

	started := time.Now()
	resp, err := factory(cfg).Chat(ctx, []llm.Message{{Role: "user", Content: "ping"}}, llm.ChatOptions{MaxTokens: 1})
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "model": resp.Model, "ms": time.Since(started).Milliseconds()})
}
