package app

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// DefaultExternalTimeout — предел ожидания внешней системы при сборке
// контекста: интерфейс не должен «зависать» из-за недоступной Jira.
const DefaultExternalTimeout = 3 * time.Second

// ExternalFetcher читает документ внешней системы по ссылке артефакта.
// Реализует *mcp.Registry; в тестах подменяется.
type ExternalFetcher interface {
	FetchExternal(ctx context.Context, ref domain.ExternalRef) (*domain.ExternalDocument, error)
}

// externalState — подключённый внешний источник Context Builder.
type externalState struct {
	fetcher  ExternalFetcher
	timeout  time.Duration
	logf     func(string)
	mu       sync.Mutex
	warnings []string
}

// SetExternal подключает внешний источник: если у артефакта в метаданных
// есть external_id или external_url, при сборке контекста его актуальное
// содержимое запрашивается у внешней системы (с таймаутом timeout, по
// умолчанию 3 с). Недоступность системы не прерывает сборку — используется
// локальная копия из .workplace/. nil отключает источник.
func (b *ContextBuilder) SetExternal(f ExternalFetcher, timeout time.Duration) {
	if f == nil {
		b.ext = nil
		return
	}
	if timeout <= 0 {
		timeout = DefaultExternalTimeout
	}
	b.ext = &externalState{fetcher: f, timeout: timeout}
}

// SetExternalLogger задаёт приёмник предупреждений о недоступном источнике
// (по умолчанию они только копятся и доступны через ExternalWarnings).
func (b *ContextBuilder) SetExternalLogger(logf func(string)) {
	if b.ext != nil {
		b.ext.logf = logf
	}
}

// ExternalWarnings возвращает предупреждения последних сборок контекста
// (внешняя система недоступна, использована локальная копия).
func (b *ContextBuilder) ExternalWarnings() []string {
	if b.ext == nil {
		return nil
	}
	b.ext.mu.Lock()
	defer b.ext.mu.Unlock()
	return append([]string(nil), b.ext.warnings...)
}

func (e *externalState) warn(msg string) {
	e.mu.Lock()
	e.warnings = append(e.warnings, msg)
	if len(e.warnings) > 50 {
		e.warnings = e.warnings[len(e.warnings)-50:]
	}
	logf := e.logf
	e.mu.Unlock()
	if logf != nil {
		logf(msg)
	}
}

// externalLabel — название системы для пометки в промпте.
func externalLabel(system string) string {
	switch system {
	case domain.SystemConfluence:
		return "Confluence"
	case domain.SystemJira:
		return "Jira"
	}
	return "внешняя система"
}

// content возвращает текст артефакта для промпта: актуальный внешний
// (с пометкой источника) или локальный, если ссылки нет либо система
// недоступна.
func (b *ContextBuilder) content(a *domain.Artifact) string {
	if a == nil {
		return ""
	}
	if b.ext == nil {
		return a.Content
	}
	ref, ok := domain.ExternalRefOf(a.Metadata)
	if !ok {
		return a.Content
	}
	ctx, cancel := context.WithTimeout(context.Background(), b.ext.timeout)
	defer cancel()
	doc, err := b.ext.fetcher.FetchExternal(ctx, ref)
	if err != nil || doc == nil || strings.TrimSpace(doc.Content) == "" {
		reason := "пустой ответ"
		if err != nil {
			reason = err.Error()
		}
		b.ext.warn(fmt.Sprintf("внешний источник %s для %q недоступен, использована локальная копия: %s",
			externalLabel(ref.System), a.ID, reason))
		return a.Content
	}
	return fmt.Sprintf("[Внешний источник: %s] Актуальные требования:\n%s", externalLabel(ref.System), doc.Content)
}

// withExternal возвращает копии артефактов с актуальным содержимым;
// внешние запросы выполняются параллельно, порядок сохраняется.
func (b *ContextBuilder) withExternal(list []*domain.Artifact) []*domain.Artifact {
	if b.ext == nil {
		return list
	}
	out := make([]*domain.Artifact, len(list))
	var wg sync.WaitGroup
	for i, a := range list {
		cp := *a
		out[i] = &cp
		wg.Add(1)
		go func(src, dst *domain.Artifact) {
			defer wg.Done()
			dst.Content = b.content(src)
		}(a, out[i])
	}
	wg.Wait()
	return out
}
