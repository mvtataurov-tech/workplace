package app

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// ProjectConfig — настройки генерации кода проекта
// (секция языка в .workplace/config.yaml).
type ProjectConfig struct {
	Language       domain.Language // язык кода (пусто — Go)
	Framework      string          // фреймворк: gin, django, express, ...
	TestFramework  string          // тестовый фреймворк: testify, pytest, jest, ...
	SkipValidation bool            // не запускать форматтеры и линтеры после генерации
}

// normalized возвращает конфигурацию с подставленными значениями по умолчанию.
func (c ProjectConfig) normalized() ProjectConfig {
	if !c.Language.Valid() {
		c.Language = domain.DefaultLanguage
	}
	return c
}

// projectFile — ключи config.yaml, относящиеся к генерации кода.
// Остальные ключи (theme, keybindings) читает пакет ui.
type projectFile struct {
	Language      string `yaml:"language"`
	Framework     string `yaml:"framework"`
	TestFramework string `yaml:"test_framework"`
	Validate      *bool  `yaml:"validate"`
}

// LoadProjectConfig читает настройки генерации из YAML-файла path.
// Приоритет языка: значение language из файла → автоопределение по
// файлам каталога projectDir (go.mod, package.json, requirements.txt, ...)
// → Go. Отсутствие файла — не ошибка. При ошибке (битый YAML,
// неизвестный язык) возвращается рабочая конфигурация с автоопределённым
// языком вместе с ошибкой.
func LoadProjectConfig(path, projectDir string) (ProjectConfig, error) {
	var cfg ProjectConfig
	var errs []error

	var raw projectFile
	data, err := os.ReadFile(path)
	switch {
	case err == nil:
		if err := yaml.Unmarshal(data, &raw); err != nil {
			errs = append(errs, fmt.Errorf("app: разбор конфига %s: %w", path, err))
			raw = projectFile{}
		}
	case !errors.Is(err, os.ErrNotExist):
		errs = append(errs, fmt.Errorf("app: чтение конфига %s: %w", path, err))
	}

	lang, err := domain.ParseLanguage(raw.Language)
	if err != nil {
		errs = append(errs, fmt.Errorf("app: %s: %w", path, err))
	}
	if lang == "" {
		lang = domain.DetectLanguage(projectDir)
	}
	cfg.Language = lang
	cfg.Framework = strings.TrimSpace(raw.Framework)
	cfg.TestFramework = strings.TrimSpace(raw.TestFramework)
	cfg.SkipValidation = raw.Validate != nil && !*raw.Validate

	return cfg.normalized(), errors.Join(errs...)
}
