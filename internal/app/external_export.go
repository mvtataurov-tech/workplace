package app

import (
	"context"
	"fmt"
	"time"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// DefaultExportTimeout — общий предел экспорта историй при утверждении этапа.
const DefaultExportTimeout = 20 * time.Second

// taskCreator — действие «создать задачу» внешней системы (Jira).
type taskCreator interface {
	CreateTask(ctx context.Context, task domain.ExternalTask) (*domain.ExternalTask, error)
}

// exportStore — хранилище артефактов для записи ссылок на внешние задачи.
type exportStore interface {
	Load(id string) (*domain.Artifact, error)
	Save(a *domain.Artifact) error
}

// StoryExporter создаёт в Jira задачи для историй при утверждении этапа
// Stories и записывает ключ и ссылку в метаданные артефакта (external_id,
// external_url, external_system), поэтому повторное утверждение не создаёт
// дубликатов. Сбой внешней системы не прерывает утверждение этапа: он
// попадает в журнал, а экспорт останавливается (система, скорее всего,
// недоступна — не тратим время на остальные истории).
type StoryExporter struct {
	store   exportStore
	tools   taskCreator
	logf    func(string)
	timeout time.Duration
}

// NewStoryExporter создаёт экспортёр. logf может быть nil.
func NewStoryExporter(store exportStore, tools taskCreator, logf func(string)) *StoryExporter {
	return &StoryExporter{store: store, tools: tools, logf: logf, timeout: DefaultExportTimeout}
}

func (e *StoryExporter) warn(format string, args ...any) {
	if e.logf != nil {
		e.logf(fmt.Sprintf(format, args...))
	}
}

// OnApproved — обработчик для StageManager.SetApprovalHook.
func (e *StoryExporter) OnApproved(stage domain.Stage, artifacts []*domain.Artifact) {
	if stage != domain.StageStories || e.tools == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), e.timeout)
	defer cancel()

	for _, a := range artifacts {
		if a.Type != domain.ArtifactStory {
			continue
		}
		cur, err := e.store.Load(a.ID) // свежая копия (статус уже approved)
		if err != nil {
			e.warn("экспорт %q в Jira: чтение артефакта: %v", a.ID, err)
			continue
		}
		if _, linked := domain.ExternalRefOf(cur.Metadata); linked {
			continue // уже связана с внешней задачей
		}
		task, err := e.tools.CreateTask(ctx, domain.ExternalTask{Title: cur.Title, Description: cur.Content})
		if err != nil {
			e.warn("экспорт %q в Jira не выполнен, остальные истории пропущены: %v", a.ID, err)
			return
		}
		if cur.Metadata == nil {
			cur.Metadata = map[string]string{}
		}
		cur.Metadata[domain.MetaExternalID] = task.ID
		cur.Metadata[domain.MetaExternalURL] = task.URL
		cur.Metadata[domain.MetaExternalSystem] = domain.SystemJira
		if err := e.store.Save(cur); err != nil {
			e.warn("экспорт %q: задача %s создана, но ссылка не сохранена: %v", a.ID, task.ID, err)
		}
	}
}
