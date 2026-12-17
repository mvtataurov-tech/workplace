package llm

import (
	"errors"
	"fmt"
)

// Project — проектные компоненты LLM-клиента: кэш ответов, журнал ошибок и
// путь к .workplace/config.yaml. Один Project разделяется всеми клиентами
// процесса (например, при смене настроек в веб-интерфейсе клиент
// пересоздаётся, а кэш и журнал остаются).
type Project struct {
	Cache      *Cache
	Logger     *FileLogger
	ConfigPath string
}

// OpenProject открывает кэш (настройки cache: из configPath) и журнал.
// Проблемы не фатальны: клиент работает без недоступного компонента, а
// описания проблем возвращаются отдельно.
func OpenProject(configPath, cacheDir, logPath string) (*Project, []error) {
	p := &Project{ConfigPath: configPath}
	var warns []error

	cache, err := OpenCache(configPath, cacheDir)
	if err != nil {
		warns = append(warns, fmt.Errorf("кэш LLM: %w", err))
	}
	p.Cache = cache // при ошибке конфига OpenCache возвращает кэш с настройками по умолчанию

	if logPath != "" {
		logger, err := NewFileLogger(logPath)
		if err != nil {
			warns = append(warns, fmt.Errorf("журнал LLM: %w", err))
		} else {
			p.Logger = logger
		}
	}
	return p, warns
}

// OpenDefaultProject — OpenProject с путями по умолчанию (.workplace/...).
func OpenDefaultProject() (*Project, []error) {
	return OpenProject(DefaultProjectConfigPath, DefaultCacheDir, DefaultLogPath)
}

// NewClient накладывает секцию llm из config.yaml на cfg и создаёт клиент
// с общим кэшем и журналом. Ошибка конфига не мешает созданию клиента.
func (p *Project) NewClient(cfg Config) (*LLMClient, error) {
	var err error
	if p != nil && p.ConfigPath != "" {
		cfg, err = ApplyProjectConfig(cfg, p.ConfigPath)
	}
	if cfg.Retry != nil {
		if verr := cfg.Retry.Validate(); verr != nil {
			err = errors.Join(err, verr)
			cfg.Retry = nil
		}
	}
	var client *LLMClient
	if p != nil {
		client = NewLLMClient(cfg, p.Cache)
		if p.Logger != nil {
			client.SetLogger(p.Logger)
		}
	} else {
		client = NewLLMClient(cfg)
	}
	return client, err
}

// Close закрывает журнал.
func (p *Project) Close() error {
	if p == nil {
		return nil
	}
	if p.Cache != nil {
		p.Cache.Flush() // отложенные счётчики статистики
	}
	if p.Logger == nil {
		return nil
	}
	return p.Logger.Close()
}
