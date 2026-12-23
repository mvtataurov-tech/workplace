package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// TestMain — точка входа тестов пакета. Схема БД инициализируется не здесь,
// а в newTestStore на каждый тест: shared-cache БД с пустым именем
// (file::memory:?cache=shared) одна на весь процесс, поэтому для изоляции
// тестов используется именованная база file:<t.Name()>?mode=memory&cache=shared.
func TestMain(m *testing.M) {
	os.Exit(m.Run())
}

// newTestStore создаёт стор на in-memory SQLite (modernc.org/sqlite):
// режим memory + cache=shared держит БД в памяти и позволяет нескольким
// соединениям пула видеть одни и те же данные. Имя базы уникально на тест —
// иначе все тесты делили бы одну БД и текли бы друг друга.
func newTestStore(t *testing.T) *SQLiteTaskStore {
	t.Helper()
	dsn := fmt.Sprintf(
		"file:%s?mode=memory&cache=shared&_pragma=foreign_keys(1)", t.Name(),
	)
	db, err := sql.Open("sqlite", dsn)
	require.NoError(t, err, "открытие in-memory БД")
	t.Cleanup(func() { _ = db.Close() })

	s := &SQLiteTaskStore{
		db:        db,
		path:      ":memory:",
		epicID:    DefaultEpicID,
		epicTitle: DefaultEpicTitle,
	}
	require.NoError(t, InitSchema(db), "инициализация схемы")
	return s
}

// seedEpic кладёт строку эпика (FK-родитель для фич при foreign_keys=ON).
func seedEpic(t *testing.T, s *SQLiteTaskStore) {
	t.Helper()
	require.NoError(t, s.Upsert(&TaskMeta{
		ID:     DefaultEpicID,
		Type:   TaskEpic,
		Title:  "Эпик авторизации",
		Status: domain.TaskDraft,
	}))
}

// seedFeature кладёт фичу-родителя для историй.
func seedFeature(t *testing.T, s *SQLiteTaskStore, id string) {
	t.Helper()
	require.NoError(t, s.SaveFeature(&domain.Feature{
		ID:       id,
		ParentID: DefaultEpicID,
		Title:    "Фича " + id,
		Status:   domain.TaskDraft,
	}))
}

// --- TestCreateAndGetStory ------------------------------------------------------

func TestCreateAndGetStory(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	seedEpic(t, s)
	seedFeature(t, s, "feature_auth")

	story := &domain.Story{
		ID:       "story_login",
		ParentID: "feature_auth",
		Title:    "Вход по email и паролю",
		Status:   domain.TaskDraft,
		Priority: domain.PriorityHigh,
		Branch:   "feature/story_login",
	}

	// Создание строгим INSERT.
	require.NoError(t, s.CreateStory(ctx, story))
	require.Equal(t, domain.TaskDraft, story.Status) // дефолт проставлен в структуру

	// Чтение обратно: все метаданные восстановлены (кроме Content — он живёт
	// в .workplace/stories/<id>.md).
	got, err := s.LoadStory("story_login")
	require.NoError(t, err)
	require.Equal(t, "story_login", got.ID)
	require.Equal(t, "feature_auth", got.ParentID)
	require.Equal(t, "Вход по email и паролю", got.Title)
	require.Equal(t, domain.TaskDraft, got.Status)
	require.Equal(t, domain.PriorityHigh, got.Priority)
	require.Equal(t, "feature/story_login", got.Branch)

	// Дубликат id — строгий INSERT обязан вернуть ErrExists.
	dup := &domain.Story{ID: "story_login", ParentID: "feature_auth", Title: "Другая"}
	err = s.CreateStory(ctx, dup)
	require.ErrorIs(t, err, ErrExists)

	// Отсутствующая история — ErrNotFound (он же оборачивает sql.ErrNoRows).
	_, err = s.LoadStory("story_missing")
	require.ErrorIs(t, err, ErrNotFound)
	require.ErrorIs(t, err, sql.ErrNoRows)

	// SaveStory поверх существующей — upsert без ошибки, статус обновлён.
	got.Status = domain.TaskInProgress
	require.NoError(t, s.SaveStory(got))
	reloaded, err := s.LoadStory("story_login")
	require.NoError(t, err)
	require.Equal(t, domain.TaskInProgress, reloaded.Status)

	// Фича не должна находиться как история (фильтр по type).
	_, err = s.LoadStory("feature_auth") // фича есть, но тип другой
	require.ErrorIs(t, err, ErrNotFound)
}

// --- TestGetTaskTree -------------------------------------------------------------

func TestGetTaskTree(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	seedEpic(t, s)
	seedFeature(t, s, "feature_auth")
	seedFeature(t, s, "feature_ui")

	// Вставляем в порядке, отличном от алфавитного: дерево обязано
	// вернуть всё, отсортированное по ID.
	for _, id := range []string{"story_zxc", "story_login", "story_logout"} {
		parent := "feature_auth"
		if id == "story_zxc" {
			parent = "feature_ui"
		}
		require.NoError(t, s.CreateStory(ctx, &domain.Story{
			ID:       id,
			ParentID: parent,
			Title:    "История " + id,
			Status:   domain.TaskDraft,
		}))
	}

	tree, err := s.GetTaskTree(ctx)
	require.NoError(t, err)

	// Корень: ID из стора; заголовок — из строки эпика в БД (приоритетнее
	// SetEpic-значения по умолчанию).
	require.Equal(t, DefaultEpicID, tree.EpicID)
	require.Equal(t, "Эпик авторизации", tree.EpicTitle)

	// Две фичи, отсортированные по ID.
	require.Len(t, tree.Features, 2)
	require.Equal(t, "feature_auth", tree.Features[0].ID)
	require.Equal(t, "feature_ui", tree.Features[1].ID)

	// Вложенность: истории привязаны к своим фичам.
	auth := tree.Features[0]
	ui := tree.Features[1]
	require.Len(t, auth.Stories, 2)
	require.Len(t, ui.Stories, 1)

	// Сортировка детей по ID (вставка была zxc → login → logout).
	require.Equal(t, "story_login", auth.Stories[0].ID)
	require.Equal(t, "story_logout", auth.Stories[1].ID)
	require.Equal(t, "feature/story_zxc", ui.Stories[0].Branch+"") // branch пустой — просто проверка вхождения
	require.Equal(t, "story_zxc", ui.Stories[0].ID)

	// Пустое дерево: стор без данных (отдельная БД теста не нужна — чистим).
	empty := newTestStore(t)
	emptyTree, err := empty.GetTaskTree(ctx)
	require.NoError(t, err)
	require.Empty(t, emptyTree.Features)
}

// --- TestUpdateStatusCascading (TT-03) ---------------------------------------------

func TestUpdateStatusCascading(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	seedEpic(t, s)
	seedFeature(t, s, "feature_auth") // истории: s1, s2
	seedFeature(t, s, "feature_ui")   // истории:  s3

	for _, id := range []string{"story_s1", "story_s2"} {
		require.NoError(t, s.CreateStory(ctx, &domain.Story{
			ID: id, ParentID: "feature_auth", Title: id, Status: domain.TaskDraft,
		}))
	}
	require.NoError(t, s.CreateStory(ctx, &domain.Story{
		ID: "story_s3", ParentID: "feature_ui", Title: "story_s3", Status: domain.TaskDraft,
	}))

	statusOf := func(id string) domain.TaskStatus {
		t.Helper()
		meta, err := s.Get(id)
		require.NoError(t, err)
		return meta.Status
	}

	// Исходно всё draft.
	for _, id := range []string{DefaultEpicID, "feature_auth", "feature_ui", "story_s1"} {
		require.Equal(t, domain.TaskDraft, statusOf(id), "исходный статус %s", id)
	}

	// 1. s1 → in_progress: фича auth → in_progress; эпик (f1=in_progress,
	//    f2=draft) → in_progress (есть работа).
	require.NoError(t, s.UpdateStatus(ctx, "story_s1", domain.TaskInProgress))
	require.Equal(t, domain.TaskInProgress, statusOf("feature_auth"))
	require.Equal(t, domain.TaskInProgress, statusOf(DefaultEpicID))

	// 2. s2 → done: у фичи осталась in_progress-история → фича не меняется;
	//    эпик тоже.
	require.NoError(t, s.UpdateStatus(ctx, "story_s2", domain.TaskDone))
	require.Equal(t, domain.TaskInProgress, statusOf("feature_auth"))
	require.Equal(t, domain.TaskInProgress, statusOf(DefaultEpicID))

	// 3. s1 → done: все истории фичи done → фича done; эпик (f1=done,
	//    f2=draft): не все done и нет активных → draft.
	require.NoError(t, s.UpdateStatus(ctx, "story_s1", domain.TaskDone))
	require.Equal(t, domain.TaskDone, statusOf("feature_auth"))
	require.Equal(t, domain.TaskDraft, statusOf(DefaultEpicID))

	// 4. Последняя история второй фичи → done: обе фичи done → эпик done.
	require.NoError(t, s.UpdateStatus(ctx, "story_s3", domain.TaskDone))
	require.Equal(t, domain.TaskDone, statusOf("feature_ui"))
	require.Equal(t, domain.TaskDone, statusOf(DefaultEpicID))

	// 5. Прямой RecalculateParentStatuses: правим статус мимо UpdateStatus
	//    (прямой SQL) и пересобираем вручную.
	_, err := s.db.ExecContext(ctx,
		`UPDATE tasks SET status = 'in_progress' WHERE id = 'story_s3'`)
	require.NoError(t, err)
	require.Equal(t, domain.TaskDone, statusOf("feature_ui"), "до пересчёта фича устарела")

	require.NoError(t, s.RecalculateParentStatuses(ctx, "story_s3"))
	require.Equal(t, domain.TaskInProgress, statusOf("feature_ui"))
	require.Equal(t, domain.TaskInProgress, statusOf(DefaultEpicID))

	// 6. Ошибки: неизвестный статус и отсутствующая задача.
	require.NoError(t, s.UpdateStatus(ctx, "story_s3", domain.TaskDone)) // восстановили
	err = s.UpdateStatus(ctx, "story_s3", domain.TaskStatus("weird"))
	require.Error(t, err) // валидация статуса до обращения к БД
	require.ErrorIs(t, err, ErrNotFound)
	// require.ErrorIs(ErrNotFound) сработает только для неизвестного id —
	// проверяем отдельно:
	err = s.UpdateStatus(ctx, "story_ghost", domain.TaskDone)
	require.ErrorIs(t, err, ErrNotFound)

	// updated_at предка обновился вместе со статусом.
	meta, err := s.Get("feature_ui")
	require.NoError(t, err)
	require.False(t, meta.UpdatedAt.IsZero())
}