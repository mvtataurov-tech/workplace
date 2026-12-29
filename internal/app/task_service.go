package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/storage"
	sqlitestore "github.com/mvtataurov-tech/workplace/internal/infrastructure/storage/sqlite"
	"github.com/mvtataurov-tech/workplace/internal/pkg/metrics"
)

// taskStorer — узкий интерфейс хранилища задач (реализация —
// storage.TaskStore или sqlite.SQLiteTaskStore).
type taskStorer interface {
	SaveFeature(f *domain.Feature) error
	SaveStory(s *domain.Story) error
	LoadFeature(id string) (*domain.Feature, error)
	LoadStory(id string) (*domain.Story, error)
	ListFeatures() ([]*domain.Feature, error)
	ListStories() ([]*domain.Story, error)
}

// taskGit — узкий интерфейс git для таск-трекера (реализация — git.GitManager).
type taskGit interface {
	CreateBranch(name string) error
	Checkout(branch string) error
	GetCurrentBranch() (string, error)
	// PullRequestState — «OPEN» / «MERGED» / «CLOSED» или «» (PR нет).
	PullRequestState(branch string) (string, error)
}

// batchPRStater — необязательный интерфейс git: состояния PR для набора
// веток одним запросом (git.GitManager.PullRequestStates через gh pr list).
// SyncStatuses использует его при наличии и откатывается на поштучные
// PullRequestState, если реализатора нет или batch-запрос упал.
type batchPRStater interface {
	PullRequestStates(branches []string) (map[string]string, error)
}

// ctxBatchPRStater — необязательный интерфейс git: batch-состояния PR с
// контекстом отмены (git.GitManager.PullRequestStatesCtx: gh pr list
// запускается через exec.CommandContext и убивается при cancel).
// Предпочитается batchPRStater.
type ctxBatchPRStater interface {
	PullRequestStatesCtx(ctx context.Context, branches []string) (map[string]string, error)
}

// ctxPullRequestStater — необязательный интерфейс git: состояние PR одной
// ветки с контекстом отмены (git.GitManager.PullRequestStateCtx: процесс
// `gh pr view` убивается exec.CommandContext при cancel). queryPRStatesPerBranch
// использует его при наличии; без него fallback-путь отменяется только до
// старта запроса (legacy PullRequestState блокирующего контекста не знает).
type ctxPullRequestStater interface {
	PullRequestStateCtx(ctx context.Context, branch string) (string, error)
}

// parentStatusRecalculator — необязательный интерфейс хранилища задач:
// пересчёт статусов предков из статусов их детей (TT-03: статус фичи
// выводится из историй, статус эпика — из фич). Реализует
// sqlite.SQLiteTaskStore; файловый storage.TaskStore интерфейс не реализует
// (его EffectiveStatus считается in-memory в domain.BuildTaskTree), поэтому
// сервис проверяет его через type assertion и при отсутствии ничего не делает.
type parentStatusRecalculator interface {
	RecalculateParentStatuses(ctx context.Context, id string) error
}

// DefaultEpicID — ID корня дерева, пока эпик не задан явно.
const DefaultEpicID = "epic_001"

// syncParallelism — потолок одновременных запросов состояния PR при
// синхронизации статусов (fallback-путь без batchPRStater).
// PullRequestState — внешний процесс `gh pr view` на каждую ветку;
// лимит (5–10) удерживает разумную нагрузку на gh/GitHub.
const syncParallelism = 8

// --- выбор хранилища задач ------------------------------------------------------

// InitTaskStore выбирает хранилище задач таск-трекера: SQLite-first с
// плавным откатом на файловое. Пустой dir → storage.DefaultDir (.workplace).
//
// Алгоритм:
//  1. sqlite.New открывает (или создаёт вместе со схемой) .workplace/tasks.db;
//  2. БД пуста, но в features/ и stories/ есть legacy .md-задачи —
//     дружественное предупреждение с рекомендацией запустить миграцию
//     `go run ./cmd/migrate-tasks` (свежий проект без задач молчит);
//  3. SQLite не открылся (битый файл, права) — fallback на storage.TaskStore
//     с предупреждением: трекер продолжает работать как раньше.
//
// Возвращённый стор годится и в NewTaskService, и в NewStatusSync (тот
// принимает интерфейс statusStories{LoadStory, SaveStory}).
func InitTaskStore(dir string) (taskStorer, []error) {
	if dir == "" {
		dir = storage.DefaultDir
	}
	dbPath := filepath.Join(dir, sqlitestore.DBFileName)
	_, dbErr := os.Stat(dbPath)
	dbExisted := dbErr == nil

	s, err := sqlitestore.New(dir) // создаёт файл и схему, если их нет
	if err != nil {
		return storage.NewTaskStore(dir), []error{fmt.Errorf(
			"tasks: SQLite %s недоступен (%v) — fallback на файловое хранилище; "+
				"проверьте файл и при необходимости удалите его и запустите миграцию заново",
			dbPath, err)}
	}

	var warns []error
	tasks, qerr := s.All()
	if qerr != nil {
		warns = append(warns, fmt.Errorf("tasks: чтение %s: %v (продолжаем с SQLite)", dbPath, qerr))
		return s, warns
	}

	// Пустая БД + legacy .md-задачи → подсказать миграцию.
	if len(tasks) == 0 {
		if n := countLegacyTaskFiles(dir); n > 0 {
			hint := ""
			if !dbExisted {
				hint = " (файл создан при старте — данных в нём ещё нет)"
			}
			warns = append(warns, fmt.Errorf(
				"tasks: БД %s пуста%s, а legacy-задач в %s/ и %s/ найдено: %d "+
					"— выполните миграцию метаданных: go run ./cmd/migrate-tasks",
				dbPath, hint, storage.FeaturesDir, storage.StoriesDir, n))
		}
	}
	return s, warns
}

// countLegacyTaskFiles считает *.md-задачи в подпапках features/ и stories/
// (несуществующие папки пропускаются).
func countLegacyTaskFiles(dir string) int {
	n := 0
	for _, sub := range []string{storage.FeaturesDir, storage.StoriesDir} {
		entries, err := os.ReadDir(filepath.Join(dir, sub))
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".md") {
				n++
			}
		}
	}
	return n
}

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

// recalcAncestorStatuses best-effort пересчитывает статусы предков истории
// из её детей (TT-03): фича выводится из историй, эпик — из фич. Вызывается
// после успешного SaveStory; контекст — context.Background() (см.
// recalcAncestorStatusesCtx для отменяемого варианта).
func (s *TaskService) recalcAncestorStatuses(storyID string) {
	s.recalcAncestorStatusesCtx(context.Background(), storyID)
}

// recalcAncestorStatusesCtx — recalcAncestorStatuses под контекстом
// вызывающего (SyncStatuses прокидывает свой ctx, чтобы отмена
// синхронизации гасила и пересчёт в хранилище). Ошибка намеренно
// игнорируется: статус истории уже сохранён, а отображаемый статус фичи
// в любом случае выводится in-memory (domain.FeatureNode.EffectiveStatus)
// — пересчёт в БД лишь держит хранилище и UI-дерево согласованными.
// Хранилище без реализации интерфейса (файловый TaskStore) отбрасывается
// type assertion'ом.
func (s *TaskService) recalcAncestorStatusesCtx(ctx context.Context, storyID string) {
	if rs, ok := s.store.(parentStatusRecalculator); ok {
		_ = rs.RecalculateParentStatuses(ctx, storyID)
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
	if err := s.store.SaveStory(st); err != nil {
		return err
	}
	s.recalcAncestorStatuses(st.ID) // TT-03: статус фичи/эпика — из детей
	return nil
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
	s.recalcAncestorStatuses(id) // TT-03: статус фичи/эпика — из детей
	s.notifyStatus(st)
	return nil
}

// prQuery — результат запроса состояния PR одной истории (индексируется
// позицией истории в срезе, поэтому пишется из горутин без блокировок).
type prQuery struct {
	state string
	err   error
}

// SyncResult — итог асинхронной синхронизации (SyncStatusesAsync).
type SyncResult struct {
	Changed []string // ID изменённых историй
	Err     error    // объединённые ошибки отдельных историй
}

// SyncStatusesAsync запускает SyncStatuses в горутине и сразу возвращает
// канал результата (буфер 1 — горутина не зависнет, если результат никто
// не читает). TUI вызывает её при открытии экрана задач: состояния PR
// подтягиваются фоном, интерфейс не блокируется; результат приходит
// отдельным tea.Msg. Число активных синхронизаций видно в метрике
// workplace_task_sync_inflight.
func (s *TaskService) SyncStatusesAsync() <-chan SyncResult {
	out := make(chan SyncResult, 1)
	metrics.Default.AddGauge("workplace_task_sync_inflight", nil, 1)
	go func() {
		defer metrics.Default.AddGauge("workplace_task_sync_inflight", nil, -1)
		changed, err := s.SyncStatuses()
		out <- SyncResult{Changed: changed, Err: err}
	}()
	return out
}

// SyncStatuses синхронизирует статусы историй с pull request'ами их
// веток (внешняя точка входа; контекст — context.Background()).
// Отменяемый вариант — syncStatuses(ctx): его используют вызывающие
// с собственным контекстом (закрытие приложения, таймаут сессии).
func (s *TaskService) SyncStatuses() ([]string, error) {
	return s.syncStatuses(context.Background())
}

// syncStatuses синхронизирует статусы историй с pull request'ами их
// веток: MERGED → done, OPEN → in_progress (только из draft).
// Закрытый без слияния PR статус не меняет. Возвращает ID изменённых
// историй; ошибки по отдельным историям не прерывают проход и
// возвращаются объединённо.
//
// Выполняется в две фазы:
//
//  1. Состояния PR запрашиваются одним из двух путей:
//     • batch — git реализует ctxBatchPRStater/batchPRStater (gh pr list:
//     ОДИН внешний процесс на все ветки); при ошибке batch-запроса — откат;
//     • fallback — конкурентные gh pr view (errgroup.WithContext +
//     SetLimit(syncParallelism)), результаты пишутся в разные ячейки среза.
//  2. Статусы применяются ПОСЛЕДОВАТЕЛЬНО в порядке историй: порядок
//     changed и объединённых ошибок, вызовы SaveStory и хука статуса —
//     детерминированные, как при полностью последовательной реализации.
//
// Отмена: ctx прокидывается в оба пути запроса (PullRequestStateCtx /
// PullRequestStatesCtx — gh-процессы убиваются exec.CommandContext) и в
// пересчёт статусов предков; горутины, не успевшие стартовать под
// лимитом, коротко замыкаются на ctx.Err(), а фаза 2 собирает ошибки
// отменённых историй в общий результат.
func (s *TaskService) syncStatuses(ctx context.Context) ([]string, error) {
	start := time.Now()
	defer func() { metrics.ObserveOp("tasks.sync_statuses", time.Since(start)) }()

	if s.git == nil {
		return nil, fmt.Errorf("app: tasks: git не настроен")
	}
	stories, err := s.store.ListStories()
	if err != nil {
		return nil, err
	}

	// Кандидаты на запрос: есть ветка и история ещё не done.
	var candidates []int
	for i, st := range stories {
		if st.Branch != "" && st.Status != domain.TaskDone {
			candidates = append(candidates, i)
		}
	}

	results := make([]prQuery, len(stories))

	// Явная синхронизация не должна читать закэшированные для TUI состояния.
	if inv, ok := s.git.(interface{ InvalidatePRCache() }); ok {
		inv.InvalidatePRCache()
	}

	// Фаза 1: batch-путь (один gh pr list), иначе конкурентный fallback.
	if len(candidates) > 0 {
		branches := make([]string, len(candidates))
		for j, i := range candidates {
			branches[j] = stories[i].Branch
		}
		if states, berr := queryBatchPRStates(ctx, s.git, branches); berr == nil {
			for _, i := range candidates {
				results[i] = prQuery{state: states[stories[i].Branch]}
			}
		} else {
			queryPRStatesPerBranch(ctx, s.git, stories, candidates, results)
		}
	} else {
		queryPRStatesPerBranch(ctx, s.git, stories, candidates, results)
	}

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
		s.recalcAncestorStatusesCtx(ctx, st.ID) // TT-03: статус фичи/эпика — из детей
		s.notifyStatus(st)
		changed = append(changed, st.ID)
	}
	return changed, errors.Join(errs...)
}

// errNoBatchPR — git не реализует ни один из batch-интерфейсов
// состояний PR (batchPRStater/ctxBatchPRStater).
var errNoBatchPR = errors.New("app: tasks: git не поддерживает batch-запрос состояний PR")

// queryBatchPRStates — batch-состояния одним вызовом: ctx-вариант
// (PullRequestStatesCtx: gh-процесс убивается при отмене) предпочитается
// legacy batchPRStater; ни одного реализатора нет — errNoBatchPR
// (вызывающий откатывается на поштучные запросы).
func queryBatchPRStates(ctx context.Context, git taskGit, branches []string) (map[string]string, error) {
	if cs, ok := git.(ctxBatchPRStater); ok {
		return cs.PullRequestStatesCtx(ctx, branches)
	}
	if bs, ok := git.(batchPRStater); ok {
		return bs.PullRequestStates(branches)
	}
	return nil, errNoBatchPR
}

// queryPRStatesPerBranch — fallback-путь фазы 1: конкурентные запросы
// состояния PR поштучно. errgroup.WithContext(parentCtx) +
// SetLimit(syncParallelism): при отмене ctx прерываются все горутины —
// запросы к git уходят через PullRequestStateCtx (процесс gh убивается
// exec.CommandContext), а не стартовавшие горутины коротко замыкаются
// на ctx.Err(). Ошибки отдельных историй не прерывают проход — они
// пишутся в results и обрабатываются фазой 2.
func queryPRStatesPerBranch(ctx context.Context, git taskGit, stories []*domain.Story, candidates []int, results []prQuery) {
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(syncParallelism)

	cs, hasCtxAPI := git.(ctxPullRequestStater)
	for _, i := range candidates {
		i, branch := i, stories[i].Branch // захват для горутины (go 1.21)
		g.Go(func() error {
			// Контекст уже отменён — не стартовали: фиксируем ошибку
			// истории, фаза 2 соберёт её в общий результат.
			if err := ctx.Err(); err != nil {
				results[i] = prQuery{err: err}
				return nil
			}

			var state string
			var err error
			if hasCtxAPI {
				state, err = cs.PullRequestStateCtx(ctx, branch)
			} else {
				// Legacy git без контекста: отмена срабатывает до
				// старта запроса; сам вызов не прерывается.
				state, err = git.PullRequestState(branch)
			}
			results[i] = prQuery{state: state, err: err}
			// Ошибка отдельной истории не прерывает проход — она
			// сохраняется в results и обрабатывается в фазе 2.
			return nil
		})
	}
	_ = g.Wait()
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
