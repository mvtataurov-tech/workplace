package app

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// DefaultStatusSyncTimeout — предел одной отправки статуса во внешнюю систему.
const DefaultStatusSyncTimeout = 20 * time.Second

// statusPusher — отправка статуса трекера во внешнюю систему (*mcp.Jira).
type statusPusher interface {
	PushStatus(ctx context.Context, taskID, trackerStatus string) error
}

// statusStories — доступ к историям таск-трекера (storage.TaskStore).
type statusStories interface {
	LoadStory(id string) (*domain.Story, error)
	SaveStory(s *domain.Story) error
}

// artifactLoader — доступ к артефактам, где экспорт хранит ссылку на Jira.
type artifactLoader interface {
	Load(id string) (*domain.Artifact, error)
}

// StatusSync отправляет статусы историй таск-трекера в Jira. Источник
// истины — трекер: статус в Jira перезаписывается, обратно ничего не
// читается. Отправка идёт в фоне и не блокирует интерфейс; сбой Jira
// попадает в журнал и не откатывает смену статуса в трекере. Отправки
// выполняются строго по очереди, и каждая берёт актуальный статус из
// хранилища, поэтому быстрая серия смен (draft → in_progress → done)
// завершается правильным итоговым статусом.
type StatusSync struct {
	stories   statusStories
	artifacts artifactLoader
	push      statusPusher
	logf      func(string)
	timeout   time.Duration

	order sync.Mutex     // очередность отправок
	wg    sync.WaitGroup // для Wait
}

// NewStatusSync создаёт синхронизацию. artifacts может быть nil; logf — nil.
func NewStatusSync(stories statusStories, artifacts artifactLoader, push statusPusher, logf func(string)) *StatusSync {
	return &StatusSync{stories: stories, artifacts: artifacts, push: push, logf: logf, timeout: DefaultStatusSyncTimeout}
}

func (s *StatusSync) warn(format string, args ...any) {
	if s.logf != nil {
		s.logf(fmt.Sprintf(format, args...))
	}
}

// OnStatusChanged — обработчик для TaskService.SetStatusHook. Связь с
// задачей Jira определяется синхронно (это чтение локальных файлов и запись
// в историю в потоке вызывающего, без гонки с другими сменами статуса),
// сетевая отправка идёт в фоне.
func (s *StatusSync) OnStatusChanged(st *domain.Story) {
	if s == nil || s.push == nil || st == nil {
		return
	}
	id := st.ID
	key := s.linkedKey(st)
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.order.Lock()
		defer s.order.Unlock()
		s.send(id, key)
	}()
}

// Wait ждёт завершения всех поставленных в очередь отправок (для тестов
// и корректного завершения приложения).
func (s *StatusSync) Wait() { s.wg.Wait() }

func (s *StatusSync) send(id, key string) {
	if key == "" {
		s.warn("статус истории %q не отправлен в Jira: нет связи (external_id не задан ни у истории, ни у одноимённого артефакта)", id)
		return
	}
	st, err := s.stories.LoadStory(id)
	if err != nil {
		s.warn("статус истории %q не отправлен в Jira: чтение: %v", id, err)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), s.timeout)
	defer cancel()
	if err := s.push.PushStatus(ctx, key, string(st.Status)); err != nil {
		s.warn("статус истории %q (%s) не отправлен в Jira: %v", id, key, err)
	}
}

// linkedKey возвращает ключ задачи Jira. Если у истории его нет, ищет
// одноимённый артефакт этапа Stories (там ключ записывает экспорт при
// утверждении) и запоминает связь в истории.
func (s *StatusSync) linkedKey(st *domain.Story) string {
	if st.ExternalID != "" {
		return st.ExternalID
	}
	if s.artifacts == nil {
		return ""
	}
	a, err := s.artifacts.Load(st.ID)
	if err != nil {
		return ""
	}
	ref, ok := domain.ExternalRefOf(a.Metadata)
	if !ok || ref.System != domain.SystemJira || strings.TrimSpace(ref.ID) == "" {
		return ""
	}
	fresh, err := s.stories.LoadStory(st.ID)
	if err == nil {
		fresh.ExternalID, fresh.ExternalURL = ref.ID, ref.URL
		err = s.stories.SaveStory(fresh)
	}
	if err != nil {
		s.warn("связь истории %q с %s не сохранена: %v", st.ID, ref.ID, err)
	}
	return ref.ID
}
