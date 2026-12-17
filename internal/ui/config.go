package ui

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/storage"
)

// ConfigFileName — имя файла настроек внутри папки .workplace.
const ConfigFileName = "config.yaml"

// DefaultConfigPath — путь к конфигу интерфейса по умолчанию.
var DefaultConfigPath = filepath.Join(storage.DefaultDir, ConfigFileName)

// fileConfig — формат .workplace/config.yaml:
//
//	theme: dark            # dark | light | high-contrast
//	keybindings:
//	  save: ctrl+s
//	  approve: ctrl+enter
//	  task_tracker: ctrl+b
type fileConfig struct {
	Theme       string            `yaml:"theme"`
	Keybindings map[string]string `yaml:"keybindings"`
}

// Config — применённые настройки интерфейса.
type Config struct {
	Theme  Theme  // цветовая схема
	Keymap Keymap // горячие клавиши
}

// DefaultConfig возвращает настройки по умолчанию: тёмная тема и
// стандартная раскладка.
func DefaultConfig() Config {
	return Config{Theme: DarkTheme, Keymap: DefaultKeymap()}
}

// LoadConfig читает настройки интерфейса из YAML-файла.
//
// Всегда возвращает пригодную конфигурацию: отсутствующий файл даёт
// значения по умолчанию без ошибки; для повреждённого файла, неизвестной
// темы или некорректных клавиш соответствующая часть заменяется
// значением по умолчанию, а причины возвращаются ошибкой (её стоит
// показать пользователю, но продолжать работу можно).
func LoadConfig(path string) (Config, error) {
	cfg := DefaultConfig()
	if path == "" {
		return cfg, nil
	}

	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return cfg, nil
		}
		return cfg, fmt.Errorf("ui: чтение конфига %s: %w", path, err)
	}

	var raw fileConfig
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return cfg, fmt.Errorf("ui: разбор конфига %s: %w", path, err)
	}

	var errs []error

	theme, err := ParseTheme(raw.Theme)
	if err != nil {
		errs = append(errs, err)
	}
	cfg.Theme = theme

	keymap, err := DefaultKeymap().WithOverrides(raw.Keybindings)
	if err != nil {
		errs = append(errs, err)
	}
	cfg.Keymap = keymap

	return cfg, errors.Join(errs...)
}
