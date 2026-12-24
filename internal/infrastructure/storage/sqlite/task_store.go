package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// TaskStorer — узкий интерфейс хранилища задач, зеркало internal/app.taskStorer.
// SQLiteTaskStore его реализует, поэтому стор можно передать в
// app.NewTaskService наравне с файловым storage.TaskStore:
//
//	svc := app.NewTaskService(sqliteStore, gitManager)
type TaskStorer interface {
	SaveFeature(f *domain.Feature) error
	SaveStory(s *domain.Story) error
	LoadFeature(id string) (*domain.Feature, error)
	LoadStory(id string) (*domain.Story, error)
	ListFeatures() ([]*domain.Feature, error)
	ListStories() ([]*domain.Story, error)
}

var _ TaskStorer = (*SQLiteTaskStore)(nil)

// ErrExists — задача с таким id уже существует (строгий INSERT в CreateStory).
var ErrExists = errors.New("sqlite storage: задача уже существует")

// Наборы колонок строк фичи и истории. У историй дополнительно branch/pr_url
// из schema.sql и колонки ленивой миграции (pr_number, external_id,
// external_url) — они зеркалируют front-matter .md-файлов.
const (
	featureCols = `id, parent_id, title, status, priority`
	storyCols   = featureCols + `, branch, pr_url, external_id, pr_number, external_url`
)

// extraColumns — ленивая миграция: колонки сверх schema.sql, нужные чтобы
// LoadStory/ListStories полностью восстанавливали domain.Story (PR-номер и
// связь с внешней системой в .md живут во front-matter). Применяются один раз
// на стор (sync.Once); уже существующие колонки пропускаются.
var extraColumns = []struct{ name, ddl string }{
	{"pr_number", `ALTER TABLE tasks ADD COLUMN pr_number INTEGER NOT NULL DEFAULT 0`},
	{"external_id", `ALTER TABLE tasks ADD COLUMN external_id TEXT`},
	{"external_url", `ALTER TABLE tasks ADD COLUMN external_url TEXT`},
}

// --- запросы -----------------------------------------------------------------

const (
	// insertStorySQL — строгий INSERT истории (CreateStory): дубликат id
	// даёт ошибку UNIQUE constraint failed, которую мапим в ErrExists.
	insertStorySQL = `
INSERT INTO tasks (id, type, parent_id, title, status, priority, branch, pr_number)
VALUES (?, 'story', NULLIF(?, ''), ?, ?, ?, NULLIF(?, ''), ?)`

	// storyUpsertSQL — вставка/обновление истории (SaveStory: вызывается и из
	// SetStoryStatus, и из SyncStatuses после смены статуса).
	storyUpsertSQL = `
INSERT INTO tasks (id, type, parent_id, title, status, priority, branch, pr_url,
                   external_id, pr_number, external_url)
VALUES (?, 'story', NULLIF(?, ''), ?, ?, ?, NULLIF(?, ''), NULLIF(?, ''),
        NULLIF(?, ''), ?, NULLIF(?, ''))
ON CONFLICT(id) DO UPDATE SET
    parent_id    = excluded.parent_id,
    title        = excluded.title,
    status       = excluded.status,
    priority     = excluded.priority,
    branch       = excluded.branch,
    pr_url       = excluded.pr_url,
    external_id  = excluded.external_id,
    pr_number    = excluded.pr_number,
    external_url = excluded.external_url,
    updated_at   = ?`

	// featureUpsertSQL — вставка/обновление фичи (SaveFeature).
	featureUpsertSQL = `
INSERT INTO tasks (id, type, parent_id, title, status, priority)
VALUES (?, 'feature', NULLIF(?, ''), ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
    parent_id  = excluded.parent_id,
    title      = excluded.title,
    status     = excluded.status,
    priority   = excluded.priority,
    updated_at = ?`

	// updateStatusSQL — смена статуса; updated_at проставляется всегда.
	updateStatusSQL = `UPDATE tasks SET status = ?, updated_at = ? WHERE id = ?`

	// updatePRURLSQL — привязка pull request'а к истории.
	updatePRURLSQL = `UPDATE tasks SET pr_url = NULLIF(?, ''), updated_at = ? WHERE id = ?`

	// allTasksSQL — GetTaskTree: вся таблица одним проходом, отсортированная
	// по ID. Рекурсивный CTE сознательно не используется: дерево двух-трёх
	// уровней и таблица на сотни строк, поэтому один SELECT + сборка в памяти
	// через domain.BuildTaskTree дешевле и проще, чем обход CTE; при росте
	// таблицы ListChildren(parent_id) уже индексируется (idx_tasks_parent_id).
	allTasksSQL = `SELECT id, type, parent_id, title, status, priority, branch
                 FROM tasks ORDER BY id`

	// --- пересчёт статусов предков (TT-03) ------------------------------------
	//
	// Проверочные запросы для отладки вручную:
	//
	//   1. Родитель узла (NULL/пусто — корень):
	//        SELECT parent_id FROM tasks WHERE id = 'story_login';
	//
	//   2. Агрегат статусов прямых детей одним проходом (использует
	//      idx_tasks_parent_id) — именно его выполняет recalcAncestors:
	//        SELECT COUNT(*)                              AS total,
	//               COALESCE(SUM(status = 'done'), 0)     AS done_cnt,
	//               COALESCE(SUM(status = 'in_progress'), 0) AS active_cnt
	//        FROM tasks WHERE parent_id = 'feature_auth';
	//      (SUM по булеву выражению — идиома SQLite: true=1, false=0.)
	//
	//   3. Была ли реально изменена строка (updated_at не тронут без смены):
	//        UPDATE tasks SET status = 'done', updated_at = :now
	//        WHERE id = 'feature_auth' AND status <> 'done';

	// parentOfSQL — родитель узла; NULL/пустой parent_id означает корень.
	parentOfSQL = `SELECT parent_id FROM tasks WHERE id = ?`

	// childStatsSQL — агрегат статусов прямых детей одним проходом:
	// всего / done / in_progress (индекс idx_tasks_parent_id).
	childStatsSQL = `
SELECT COUNT(*)                                 AS total,
       COALESCE(SUM(status = 'done'), 0)        AS done_cnt,
       COALESCE(SUM(status = 'in_progress'), 0) AS active_cnt
FROM tasks WHERE parent_id = ?`

	// updateStatusIfChangedSQL — обновление только при фактической смене:
	// RowsAffected=0 → статус уже был таким, updated_at не пачкается.
	updateStatusIfChangedSQL = `UPDATE tasks SET status = ?, updated_at = ?
                              WHERE id = ? AND status <> ?`
)

// maxTreeDepth — предохранитель от зацикливания обхода предков: реальное
// дерево имеет глубину 3 (epic → feature → story), 64 с большим запасом.
const maxTreeDepth = 64

// --- контекстные методы (ядро API) ---------------------------------------------

// CreateStory создаёт историю строгим INSERT: все значения передаются
// параметрами (?-плейсхолдеры) — защита от SQL-инъекций. Если история с таким
// ID уже есть, возвращается ошибка, оборачивающая ErrExists (перезапись не
// выполняется; для этого есть SaveStory).
func (s *SQLiteTaskStore) CreateStory(ctx context.Context, st *domain.Story) error {
	if err := s.prepare(ctx); err != nil {
		return err
	}
	if st == nil {
		return errors.New("sqlite storage: create story: nil")
	}
	status, prio := st.Status, st.Priority
	if status == "" {
		status = domain.TaskDraft
	}
	if prio == "" {
		prio = domain.PriorityMedium
	}
	_, err := s.db.ExecContext(ctx, insertStorySQL,
		st.ID, st.ParentID, st.Title, string(status), string(prio),
		st.Branch, st.PRNumber,
	)
	switch {
	case isUniqueViolation(err):
		return fmt.Errorf("%w: %s", ErrExists, st.ID)
	case err != nil:
		return fmt.Errorf("sqlite storage: create story %q: %w", st.ID, err)
	}
	st.Status, st.Priority = status, prio
	return nil
}

// GetTaskTree собирает дерево Epic → Feature → Story из БД одним запросом
// (SELECT ... ORDER BY id) и строит структуру в памяти через
// domain.BuildTaskTree. Если в таблице есть строка эпика с ID корня —
// её заголовок имеет приоритет над SetEpic-значением.
func (s *SQLiteTaskStore) GetTaskTree(ctx context.Context) (*domain.TaskTree, error) {
	if err := s.prepare(ctx); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, allTasksSQL)
	if err != nil {
		return nil, fmt.Errorf("sqlite storage: task tree: %w", err)
	}
	defer rows.Close()

	var (
		features  []*domain.Feature
		stories   []*domain.Story
		epicTitle = s.epicTitle
	)
	for rows.Next() {
		var (
			id, typ, title, status, prio string
			parentID, branch             sql.NullString
		)
		if err := rows.Scan(&id, &typ, &parentID, &title, &status, &prio, &branch); err != nil {
			return nil, fmt.Errorf("sqlite storage: task tree scan: %w", err)
		}
		switch TaskType(typ) {
		case TaskEpic:
			if id == s.epicID && title != "" {
				epicTitle = title
			}
		case TaskFeature:
			features = append(features, &domain.Feature{
				ID:       id,
				ParentID: parentID.String,
				Title:    title,
				Status:   domain.TaskStatus(status),
				Priority: domain.Priority(prio),
			})
		case TaskStory:
			stories = append(stories, &domain.Story{
				ID:       id,
				ParentID: parentID.String,
				Title:    title,
				Status:   domain.TaskStatus(status),
				Priority: domain.Priority(prio),
				Branch:   branch.String,
			})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sqlite storage: task tree rows: %w", err)
	}
	tree, _ := domain.BuildTaskTree(s.epicID, epicTitle, features, stories)
	return tree, nil
}

// UpdateStatus меняет статус задачи и автоматически обновляет updated_at.
// Если задача не найдена — ошибка, оборачивающая ErrNotFound (который, в свою
// очередь, обёрнут над sql.ErrNoRows).
//
// Атомарность (ACID): смена статуса и пересчёт статусов всех предков из их
// детей (TT-03: feature выводится из историй, epic — из фич) выполняются в
// ОДНОЙ транзакции. Либо видны оба изменения, либо ни одного: конкурентный
// читатель дерева никогда не увидит «done-историю при in_progress-фиче».
func (s *SQLiteTaskStore) UpdateStatus(ctx context.Context, id string, status domain.TaskStatus) error {
	if !domain.IsValidTaskStatus(status) {
		return fmt.Errorf("sqlite storage: задача %q: неизвестный статус %q", id, status)
	}
	tx, err := s.beginRecalcTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback() // no-op после успешного Commit

	res, err := tx.ExecContext(ctx, updateStatusSQL,
		string(status), time.Now().UTC().Format(timeFormat), id,
	)
	if err != nil {
		return fmt.Errorf("sqlite storage: update status %q: %w", id, err)
	}
	if err := requireAffected(res, id); err != nil {
		return err
	}
	if err := recalcAncestors(ctx, tx, id); err != nil {
		return err
	}
	return tx.Commit()
}

// RecalculateParentStatuses пересчитывает статусы всех предков задачи taskID
// из статусов их детей (правило TT-03) в одной транзакции. Нужен, когда статус
// менялся в обход UpdateStatus (прямой SQL, миграция, импорт .md), а также
// для полной пересборки статусов дерева:
//
//	store.RecalculateParentStatuses(ctx, "story_login")
func (s *SQLiteTaskStore) RecalculateParentStatuses(ctx context.Context, taskID string) error {
	tx, err := s.beginRecalcTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := recalcAncestors(ctx, tx, taskID); err != nil {
		return err
	}
	return tx.Commit()
}

// beginRecalcTx открывает транзакцию для пересчёта (предваряет prepare).
func (s *SQLiteTaskStore) beginRecalcTx(ctx context.Context) (*sql.Tx, error) {
	if err := s.prepare(ctx); err != nil {
		return nil, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("sqlite storage: begin tx: %w", err)
	}
	return tx, nil
}

// recalcAncestors поднимается от startID к корню и для каждого предка считает
// статусы его прямых детей одним агрегирующим запросом (childStatsSQL), применяя
// правило TT-03 (зеркало domain.FeatureNode.EffectiveStatus):
//
//	все дети done            → parent = done
//	хотя бы один in_progress → parent = in_progress
//	иначе                    → parent = draft
//
// Обход продолжается до корня даже если статус предка не изменился (у фичи мог
// не поменяться статус, а у эпика — поменяться). Циклы в parent_id отсекаются
// visited-множеством и лимитом глубины maxTreeDepth. Все запросы идут внутри
// переданной транзакции — единый снимок данных (ACID).
func recalcAncestors(ctx context.Context, tx *sql.Tx, startID string) error {
	visited := map[string]bool{startID: true}
	current := startID
	now := time.Now().UTC().Format(timeFormat)

	for depth := 0; depth < maxTreeDepth; depth++ {
		// 1. Родитель текущего узла (idx_tasks_parent_id не нужен — PK-поиск).
		var parentID sql.NullString
		err := tx.QueryRowContext(ctx, parentOfSQL, current).Scan(&parentID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil // узел удалён по ходу обхода — останавливаемся
		}
		if err != nil {
			return fmt.Errorf("sqlite storage: recalc: родитель %q: %w", current, err)
		}
		if !parentID.Valid || parentID.String == "" {
			return nil // дошли до корня (эпик без родителя)
		}
		parent := parentID.String
		if visited[parent] {
			return fmt.Errorf("sqlite storage: recalc: цикл parent_id на %q", parent)
		}
		visited[parent] = true

		// 2. Агрегат статусов детей предка одним проходом.
		var total, doneCnt, activeCnt int
		err = tx.QueryRowContext(ctx, childStatsSQL, parent).Scan(&total, &doneCnt, &activeCnt)
		if err != nil {
			return fmt.Errorf("sqlite storage: recalc: дети %q: %w", parent, err)
		}

		// 3. Применяем правило TT-03 (пустой статус — детей нет, статус не меняем,
		//    но обход к деду продолжаем).
		if next := deriveParentStatus(total, doneCnt, activeCnt); next != "" {
			if _, err := tx.ExecContext(ctx, updateStatusIfChangedSQL,
				string(next), now, parent, string(next),
			); err != nil {
				return fmt.Errorf("sqlite storage: recalc: обновление %q: %w", parent, err)
			}
		}
		current = parent
	}
	return fmt.Errorf("sqlite storage: recalc: превышена глубина обхода (%d)", maxTreeDepth)
}

// deriveParentStatus — правило TT-03 по агрегату статусов детей.
// total == 0 (детей нет) → "" — сохранить текущий статус предка.
func deriveParentStatus(total, doneCnt, activeCnt int) domain.TaskStatus {
	switch {
	case total == 0:
		return "" // детей нет — статус не выводим
	case doneCnt == total:
		return domain.TaskDone
	case activeCnt > 0:
		return domain.TaskInProgress
	default:
		return domain.TaskDraft
	}
}

// --- реализация TaskStorer (без ctx; делегируют контекстным версиям) ----------

// SaveFeature сохраняет фичу (вставка или обновление по ID).
func (s *SQLiteTaskStore) SaveFeature(f *domain.Feature) error {
	return s.saveFeature(context.Background(), f)
}

// SaveStory сохраняет историю (вставка или обновление по ID).
func (s *SQLiteTaskStore) SaveStory(st *domain.Story) error {
	return s.saveStory(context.Background(), st)
}

// LoadFeature загружает фичу по ID (ErrNotFound, если нет).
func (s *SQLiteTaskStore) LoadFeature(id string) (*domain.Feature, error) {
	return s.loadFeature(context.Background(), id)
}

// LoadStory загружает историю по ID (ErrNotFound, если нет). Content не
// заполняется: описание живёт в .workplace/stories/<id>.md.
func (s *SQLiteTaskStore) LoadStory(id string) (*domain.Story, error) {
	return s.loadStory(context.Background(), id)
}

// ListFeatures возвращает все фичи, отсортированные по ID.
func (s *SQLiteTaskStore) ListFeatures() ([]*domain.Feature, error) {
	return s.listFeatures(context.Background())
}

// ListStories возвращает все истории, отсортированные по ID.
func (s *SQLiteTaskStore) ListStories() ([]*domain.Story, error) {
	return s.listStories(context.Background())
}

// --- внутренняя реализация -----------------------------------------------------

func (s *SQLiteTaskStore) saveFeature(ctx context.Context, f *domain.Feature) error {
	if err := s.prepare(ctx); err != nil {
		return err
	}
	if err := f.Validate(); err != nil {
		return err
	}
	status, prio := f.Status, f.Priority
	if status == "" {
		status = domain.TaskDraft
	}
	if prio == "" {
		prio = domain.PriorityMedium
	}
	_, err := s.db.ExecContext(ctx, featureUpsertSQL,
		f.ID, f.ParentID, f.Title, string(status), string(prio),
		time.Now().UTC().Format(timeFormat),
	)
	if err != nil {
		return fmt.Errorf("sqlite storage: save feature %q: %w", f.ID, err)
	}
	f.Status, f.Priority = status, prio
	return nil
}

func (s *SQLiteTaskStore) saveStory(ctx context.Context, st *domain.Story) error {
	if err := s.prepare(ctx); err != nil {
		return err
	}
	if err := st.Validate(); err != nil {
		return err
	}
	status, prio := st.Status, st.Priority
	if status == "" {
		status = domain.TaskDraft
	}
	if prio == "" {
		prio = domain.PriorityMedium
	}
	_, err := s.db.ExecContext(ctx, storyUpsertSQL,
		st.ID, st.ParentID, st.Title, string(status), string(prio),
		st.Branch, st.PRURL, st.ExternalID, st.PRNumber, st.ExternalURL,
		time.Now().UTC().Format(timeFormat),
	)
	if err != nil {
		return fmt.Errorf("sqlite storage: save story %q: %w", st.ID, err)
	}
	st.Status, st.Priority = status, prio
	return nil
}

func (s *SQLiteTaskStore) loadFeature(ctx context.Context, id string) (*domain.Feature, error) {
	if err := s.prepare(ctx); err != nil {
		return nil, err
	}
	var (
		f            domain.Feature
		parentID     sql.NullString
		status, prio string
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT `+featureCols+` FROM tasks WHERE id = ? AND type = 'feature'`, id,
	).Scan(&f.ID, &parentID, &f.Title, &status, &prio)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	if err != nil {
		return nil, fmt.Errorf("sqlite storage: load feature %q: %w", id, err)
	}
	f.ParentID = parentID.String
	f.Status = domain.TaskStatus(status)
	f.Priority = domain.Priority(prio)
	if err := f.Validate(); err != nil {
		return nil, err
	}
	return &f, nil
}

func (s *SQLiteTaskStore) loadStory(ctx context.Context, id string) (*domain.Story, error) {
	if err := s.prepare(ctx); err != nil {
		return nil, err
	}
	var (
		st                   domain.Story
		parentID, branch     sql.NullString
		prURL, extID, extURL sql.NullString
		status, prio         string
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT `+storyCols+` FROM tasks WHERE id = ? AND type = 'story'`, id,
	).Scan(&st.ID, &parentID, &st.Title, &status, &prio,
		&branch, &prURL, &extID, &st.PRNumber, &extURL)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	if err != nil {
		return nil, fmt.Errorf("sqlite storage: load story %q: %w", id, err)
	}
	st.ParentID = parentID.String
	st.Status = domain.TaskStatus(status)
	st.Priority = domain.Priority(prio)
	st.Branch = branch.String
	st.PRURL = prURL.String
	st.ExternalID = extID.String
	st.ExternalURL = extURL.String
	if err := st.Validate(); err != nil {
		return nil, err
	}
	return &st, nil
}

func (s *SQLiteTaskStore) listFeatures(ctx context.Context) ([]*domain.Feature, error) {
	if err := s.prepare(ctx); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+featureCols+` FROM tasks WHERE type = 'feature' ORDER BY id`,
	)
	if err != nil {
		return nil, fmt.Errorf("sqlite storage: list features: %w", err)
	}
	defer rows.Close()

	var out []*domain.Feature
	for rows.Next() {
		var (
			f            domain.Feature
			parentID     sql.NullString
			status, prio string
		)
		if err := rows.Scan(&f.ID, &parentID, &f.Title, &status, &prio); err != nil {
			return nil, fmt.Errorf("sqlite storage: list features scan: %w", err)
		}
		f.ParentID = parentID.String
		f.Status = domain.TaskStatus(status)
		f.Priority = domain.Priority(prio)
		out = append(out, &f)
	}
	return out, rows.Err()
}

func (s *SQLiteTaskStore) listStories(ctx context.Context) ([]*domain.Story, error) {
	if err := s.prepare(ctx); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+storyCols+` FROM tasks WHERE type = 'story' ORDER BY id`,
	)
	if err != nil {
		return nil, fmt.Errorf("sqlite storage: list stories: %w", err)
	}
	defer rows.Close()

	var out []*domain.Story
	for rows.Next() {
		var (
			st                   domain.Story
			parentID, branch     sql.NullString
			prURL, extID, extURL sql.NullString
			status, prio         string
		)
		if err := rows.Scan(&st.ID, &parentID, &st.Title, &status, &prio,
			&branch, &prURL, &extID, &st.PRNumber, &extURL); err != nil {
			return nil, fmt.Errorf("sqlite storage: list stories scan: %w", err)
		}
		st.ParentID = parentID.String
		st.Status = domain.TaskStatus(status)
		st.Priority = domain.Priority(prio)
		st.Branch = branch.String
		st.PRURL = prURL.String
		st.ExternalID = extID.String
		st.ExternalURL = extURL.String
		out = append(out, &st)
	}
	return out, rows.Err()
}

// --- миграция и helpers ----------------------------------------------------------

// prepare гарантирует, что ленивая миграция выполнена (один раз на стор).
func (s *SQLiteTaskStore) prepare(ctx context.Context) error {
	s.migrateOnce.Do(func() {
		// WithoutCancel: отмена ctx первого вызова не должна навсегда
		// кэшировать ошибку миграции.
		s.migrateErr = s.migrate(context.WithoutCancel(ctx))
	})
	return s.migrateErr
}

// migrate добавляет отсутствующие колонки из extraColumns (идемпотентно:
// существующие пропускаются по pragma_table_info).
func (s *SQLiteTaskStore) migrate(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, `SELECT name FROM pragma_table_info('tasks')`)
	if err != nil {
		return fmt.Errorf("sqlite storage: миграция: чтение колонок: %w", err)
	}
	existing := make(map[string]bool)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return fmt.Errorf("sqlite storage: миграция: scan колонки: %w", err)
		}
		existing[name] = true
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return fmt.Errorf("sqlite storage: миграция: чтение колонок: %w", err)
	}
	for _, c := range extraColumns {
		if existing[c.name] {
			continue
		}
		if _, err := s.db.ExecContext(ctx, c.ddl); err != nil {
			return fmt.Errorf("sqlite storage: миграция колонки %q: %w", c.name, err)
		}
	}
	return nil
}

// isUniqueViolation распознаёт нарушение UNIQUE-ограничения драйвера
// modernc.org/sqlite (UNIQUE constraint failed: tasks.id).
func isUniqueViolation(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}
