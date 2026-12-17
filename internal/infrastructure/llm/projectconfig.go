package llm

import (
	"errors"
	"fmt"
	"os"

	"gopkg.in/yaml.v3"
)

// llmSection — секция llm в .workplace/config.yaml:
//
//	llm:
//	  model: gpt-4
//	  fallback_model: gpt-3.5-turbo
//	  retry:
//	    max_attempts: 3
//	    initial_delay: 1s
//	    max_delay: 8s
type llmSection struct {
	LLM *struct {
		Model         string       `yaml:"model"`
		FallbackModel string       `yaml:"fallback_model"`
		Retry         *RetryConfig `yaml:"retry"`
	} `yaml:"llm"`
}

// ApplyProjectConfig накладывает секцию llm из YAML-файла path на cfg.
// Приоритет: переменная окружения WORKPLACE_LLM_MODEL > YAML > JSON-файл.
// Отсутствие файла или секции — не ошибка; при ошибке возвращается
// исходный cfg и описание проблемы.
func ApplyProjectConfig(cfg Config, path string) (Config, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return cfg, fmt.Errorf("llm: чтение конфига %s: %w", path, err)
	}
	var raw llmSection
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return cfg, fmt.Errorf("llm: секция llm в %s: %w", path, err)
	}
	if raw.LLM == nil {
		return cfg, nil
	}
	out := cfg
	if raw.LLM.Model != "" && os.Getenv(EnvModel) == "" {
		out.Model = raw.LLM.Model
	}
	if raw.LLM.FallbackModel != "" {
		out.FallbackModel = raw.LLM.FallbackModel
	}
	if raw.LLM.Retry != nil {
		if err := raw.LLM.Retry.Validate(); err != nil {
			// Неверный retry не отменяет корректные model / fallback_model.
			return out, fmt.Errorf("llm: llm.retry в %s: %w", path, err)
		}
		r := *raw.LLM.Retry
		out.Retry = &r
	}
	return out, nil
}
