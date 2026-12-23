package app

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/sync/errgroup"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// taskStorer — узкий интерфейс хранилища задач (реализация —
// storage.TaskStore).
type taskStorer interface {
	SaveFeature(f *domain.Feature) error
	SaveStory(s *domain.Story) error
	LoadFeature(id string) (*domain.Feature, error)
	LoadStory(id string) (*domain.Story, error)
	ListFeatures() ([]*domain.Feature, error)
	ListStories() ([]*domain.Story, error)
}

// taskGit — узкий интерфейс git для таск-трекера (реализация —
// git.GitManager).
type taskGit interface {
	CreateBranch(name string) error
	Checkout(branch string) error
	GetCurrentBranch() (string, error)
	// PullRequestState — «OPEN» / «MERGED» / «CLOSED» или «» (PR нет).
	PullRequestState(branch string) (string, error)
}

// DefaultEpicID — ID корня дерева, пока эпик не задан явно.
const DefaultEpicID = "epic_001"

// syncParallelism — потолок одновременных запросов состояния PR при
// синхронизации статусов. PullRequestState — внешний процесс `gh pr view`
// на каждую ветку; лимит (5–10) удерживает разумную нагрузку на gh/GitHub
// и не блокирует TUI на десятках веток.
const syncParallelism = 8

// TaskService — бизнес-логика таск-трекера: дерево Epic → Feature →
// Story, создание историй с feature-веткой и синхронизация статусов
// с pull request'ами.
type TaskService struct {
	store     taskStorer
	git       taskGit
	epicID    string
	epicTitle string
	onStatus  func(story *domain.Story) // вызывается после сохранения нового статуса истории
}

// NewTaskService создаёт сервис. git может быть nil — тогда ветки не
// создаются и статусы не синхронизируются.
func NewTaskService(store taskStorer, git taskGit) *TaskService {
	return &TaskService{store: store, git: git, epicID: DefaultEpicID, epicTitle: "Epic"}
}

// SetEpic задаёт корень дерева (ID и заголовок эпика).
func (s *TaskService) SetEpic(id, title string) {
	if id != "" {
		s.epicID = id
	}
	if title != "" {
		s.epicTitle = title
	}
}

// SetStatusHook задаёт обработчик смены статуса истории (например,
// отправка статуса в Jira). Вызывается после успешного сохранения — из
// SetStoryStatus и из SyncStatuses; получает копию истории. Обработчик
// не должен блокировать вызывающего: тяжёлую работу он выносит в горутину.
func (s *TaskService) SetStatusHook(h func(story *domain.Story)) { s.onStatus = h }

func (s *TaskService) notifyStatus(st *domain.Story) {
	if s.onStatus != nil {
		cp := *st
		s.onStatus(&cp)
	}
}

// EpicID возвращает ID корня дерева.
func (s *TaskService) EpicID() string { return s.epicID }

// CreateFeature валидирует и сохраняет фичу. Пустой ParentID —
// текущий эпик; статус по умолчанию draft.
func (s *TaskService) CreateFeature(f *domain.Feature) error {
	if f == nil {
		return fmt.Errorf("app: tasks: feature nil")
	}
	if f.ParentID == "" {
		f.ParentID = s.epicID
	}
	if f.Status == "" {
		f.Status = domain.TaskDraft
	}
	if err := f.Validate(); err != nil {
		return err
	}
	if _, err := s.store.LoadFeature(f.ID); err == nil {
		return fmt.Errorf("app: tasks: фича %q уже существует", f.ID)
	}
	return s.store.SaveFeature(f)
}

// SetFeatureStatus меняет статус фичи (используется веб-API
// PATCH /api/tasks/{id}/status; валидация переходов — на уровне вызывающего).
func (s *TaskService) SetFeatureStatus(id string, status domain.TaskStatus) error {
	if !domain.IsValidTaskStatus(status) {
		return fmt.Errorf("app: tasks: неизвестный статус %q", status)
	}
	f, err := s.store.LoadFeature(id)
	if err != nil {
		return err
	}
	f.Status = status
	return s.store.SaveFeature(f)
}

// CreateStory создаёт историю: проверяет, что родительская фича есть,
// создаёт feature-ветку (feature/<id>), возвращает репозиторий на
// исходную ветку и сохраняет историю с именем ветки.
//
// Ветку создаём до записи файла: если git недоступен — история не
// появляется «наполовину». Если файл не удалось записать, ветка
// остаётся (её можно удалить вручную).
func (s *TaskService) CreateStory(st *domain.Story) error {
	if st == nil {
		return fmt.Errorf("app: tasks: story nil")
	}
	if st.Status == "" {
		st.Status = domain.TaskDraft
	}
	if err := st.Validate(); err != nil {
		return err
	}
	if _, err := s.store.LoadFeature(st.ParentID); err != nil {
		return fmt.Errorf("app: tasks: родительская фича %q: %w", st.ParentID, err)
	}
	if _, err := s.store.LoadStory(st.ID); err == nil {
		return fmt.Errorf("app: tasks: история %q уже существует", st.ID)
	}

	if s.git != nil {
		branch := domain.BranchForStory(st.ID)
		if err := s.createBranchKeepingCurrent(branch); err != nil {
			return err
		}
		st.Branch = branch
	}
	return s.store.SaveStory(st)
}

// createBranchKeepingCurrent создаёт ветку и возвращает рабочее дерево
// на ту ветку, где пользователь был (CreateBranch переключает ветку,
// а остальные команды приложения коммитят в текущую).
func (s *TaskService) createBranchKeepingCurrent(branch string) error {
	prev, err := s.git.GetCurrentBranch()
	if err != nil {
		return fmt.Errorf("app: tasks: текущая ветка: %w", err)
	}
	if err := s.git.CreateBranch(branch); err != nil {
		return fmt.Errorf("app: tasks: создание ветки %q: %w", branch, err)
	}
	if prev != "" && prev != branch {
		if err := s.git.Checkout(prev); err != nil {
			return fmt.Errorf("app: tasks: возврат на ветку %q: %w", prev, err)
		}
	}
	return nil
}

// SetStoryStatus меняет статус истории.
func (s *TaskService) SetStoryStatus(id string, status domain.TaskStatus) error {
	if !domain.IsValidTaskStatus(status) {
		return fmt.Errorf("app: tasks: неизвестный статус %q", status)
	}
	st, err := s.store.LoadStory(id)
	if err != nil {
		return err
	}
	st.Status = status
	if err := s.store.SaveStory(st); err != nil {
		return err
	}
	s.notifyStatus(st)
	return nil
}

// prQuery — результат запроса состояния PR одной истории (индексируется
// позицией истории в срезе, поэтому пишется из горутин без блокировок).
type prQuery struct {
	state string
	err   error
}

// SyncStatuses синхронизирует статусы историй с pull request'ами их
// веток: MERGED → done, OPEN → in_progress (только из draft).
// Закрытый без слияния PR статус не меняет. Возвращает ID изменённых
// историй; ошибки по отдельным историям не прерывают проход и
// возвращаются объединённо.
//
// Выполняется в две фазы:
//
//  1. Состояния PR запрашиваются КОНКУРЕНТНО (errgroup с лимитом
//     syncParallelism): `gh pr view` — независимый внешний процесс на
//     каждую ветку, последовательный цикл из 20+ веток давал бы заметную
//     задержку TUI. Результаты пишутся в разные ячейки среза по индексам.
//  2. Статусы применяются ПОСЛЕДОВАТЕЛЬНО в порядке историй: порядок
//     changed и объединённых ошибок, вызовы SaveStory и хука статуса —
//     детерминированные, как при полностью последовательной реализации.
func (s *TaskService) SyncStatuses() ([]string, error) {
	if s.git == nil {
		return nil, fmt.Errorf("app: tasks: git не настроен")
	}
	stories, err := s.store.ListStories()
	if err != nil {
		return nil, err
	}

	// Фаза 1: конкурентные запросы состояний PR (с ограничением).
	results := make([]prQuery, len(stories))
	g, _ := errgroup.WithContext(context.Background())
	g.SetLimit(syncParallelism)
	for i, st := range stories {
		if st.Branch == "" || st.Status == domain.TaskDone {
			continue // не кандидаты: без ветки или уже done
		}
		i, branch := i, st.Branch // захват для горутины (go 1.21)
		g.Go(func() error {
			state, err := s.git.PullRequestState(branch)
			results[i] = prQuery{state: state, err: err}
			// Ошибка отдельной истории не прерывает проход — она
			// сохраняется в results и обрабатывается в фазе 2.
			return nil
		})
	}
	_ = g.Wait()

	// Фаза 2: применение статусов в исходном порядке историй.
	var changed []string
	var errs []error
	for i, st := range stories {
		if st.Branch == "" || st.Status == domain.TaskDone {
			continue
		}
		q := results[i]
		if q.err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", st.ID, q.err))
			continue
		}

		next := st.Status
		switch strings.ToUpper(q.state) {
		case "MERGED":
			next = domain.TaskDone
		case "OPEN":
			if st.Status == domain.TaskDraft {
				next = domain.TaskInProgress
			}
		}
		if next == st.Status {
			continue
		}
		st.Status = next
		if err := s.store.SaveStory(st); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", st.ID, err))
			continue
		}
		s.notifyStatus(st)
		changed = append(changed, st.ID)
	}
	return changed, errors.Join(errs...)
}

// Tree собирает дерево задач из хранилища.
func (s *TaskService) Tree() (*domain.TaskTree, error) {
	features, err := s.store.ListFeatures()
	if err != nil {
		return nil, err
	}
	stories, err := s.store.ListStories()
	if err != nil {
		return nil, err
	}
	tree, _ := domain.BuildTaskTree(s.epicID, s.epicTitle, features, stories)
	return tree, nil
}
