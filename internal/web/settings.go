package web

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/crypto"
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
	APIKeyAuto   bool     `json:"apiKeyAuto"`   // ключ подставлен автоматически (Ollama)
	EnvOverrides []string `json:"envOverrides"` // поля, заданные окружением
	ConfigPath   string   `json:"configPath"`

	// Из .workplace/config.yaml (секция llm), только чтение.
	FallbackModel    string           `json:"fallbackModel"`
	Retry            *llm.RetryConfig `json:"retry,omitempty"`
	ProjectOverrides []string         `json:"projectOverrides"` // поля, перекрытые config.yaml
}

// toDTO строит ответ: base — редактируемые настройки (файл + окружение),
// eff — действующие (с config.yaml); модель показывается действующая.
func toDTO(base, eff llm.Config, path string) settingsDTO {
	cfg := base.WithDefaults()
	env := llm.EnvOverrides()
	if env == nil {
		env = []string{}
	}
	proj := []string{}
	if eff.Model != base.Model {
		proj = append(proj, "model")
	}
	return settingsDTO{
		Endpoint:       cfg.Endpoint,
		Model:          eff.WithDefaults().Model,
		MaxTokens:      cfg.MaxTokens,
		TimeoutSeconds: int(cfg.Timeout / time.Second),
		Temperature:    cfg.Temperature,
		SystemPrompt:   cfg.SystemPrompt,
		StreamUsage:    cfg.StreamUsage,
		APIKeySet:      cfg.APIKey != "",
		APIKeyAuto:     cfg.APIKey == llm.DefaultOllamaAPIKey && llm.IsOllamaEndpoint(cfg.Endpoint),
		EnvOverrides:   env,
		ConfigPath:     path,

		FallbackModel:    eff.FallbackModel,
		Retry:            eff.Retry,
		ProjectOverrides: proj,
	}
}

func (s *Server) handleGetSettings(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	writeJSON(w, http.StatusOK, toDTO(s.cfg, s.effectiveLocked(), s.opts.ConfigPath))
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

// writeConfigReadError отвечает на ошибку чтения файла настроек.
// Неверный мастер-пароль выделяется кодом decryption_failed, чтобы UI
// мог запросить пароль заново (задаётся переменной WORKPLACE_MASTER_PASSWORD).
func writeConfigReadError(w http.ResponseWriter, err error) {
	if errors.Is(err, crypto.ErrDecryptionFailed) {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{
			"error": err.Error() + ". Задайте верный мастер-пароль переменной окружения " + llm.EnvMasterPassword,
			"code":  "decryption_failed",
		})
		return
	}
	writeError(w, http.StatusInternalServerError, err.Error())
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
		writeConfigReadError(w, err)
		return
	}
	skip := envSkip()
	for _, f := range s.projectOverridesLocked() {
		skip[f] = true // модель задана в config.yaml: JSON её не перекроет, не пишем лишнего
	}
	updated := apply(fileCfg, in, skip)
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
		writeConfigReadError(w, err)
		return
	}
	s.cfg = cfg
	s.provider = s.opts.NewProvider(cfg)
	writeJSON(w, http.StatusOK, toDTO(cfg, s.effectiveLocked(), s.opts.ConfigPath))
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
	resp, err := factory(cfg).Chat(ctx, []llm.Message{{Role: "user", Content: "ping"}}, llm.ChatOptions{MaxTokens: 1, NoCache: true}) // из кэша «ping» дал бы ложный успех
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "model": resp.Model, "ms": time.Since(started).Milliseconds()})
}

// handleModels — POST /api/models: список моделей сервера (GET /v1/models) для
// введённых, ещё не сохранённых настроек. Нужен выпадающему списку в окне настроек.
func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	var in settingsDTO
	if !decodeJSON(w, r, &in) {
		return
	}
	s.mu.Lock()
	cfg := apply(s.cfg, in, nil)
	factory := s.opts.NewProvider
	s.mu.Unlock()

	if err := cfg.Validate(); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	lister, ok := factory(cfg.WithDefaults()).(llm.ModelLister)
	if !ok {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": "провайдер не умеет перечислять модели"})
		return
	}
	ctx, cancel := withTimeout(r.Context())
	defer cancel()
	ids, err := lister.ListModels(ctx)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if ids == nil {
		ids = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "models": ids})
}
