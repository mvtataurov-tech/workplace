// Тесты FileStore на фикстурах internal/testdata/artifacts: сохранение,
// загрузка, обновление статуса, список по этапу, разбор front-matter,
// ошибки файловой системы, защита формата от подмены полей.
package storage

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/testutil"
)

// putFixture кладёт файл фикстуры в папку хранилища под именем <id>.md.
func putFixture(t *testing.T, dir, fixture, id string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, 0o755))
	data := testutil.Fixture(t, "artifacts/"+fixture)
	require.NoError(t, os.WriteFile(filepath.Join(dir, id+".md"), []byte(data), 0o644))
}

// ------------------------------- Конструктор --------------------------

func TestFileStore_New(t *testing.T) {
	t.Parallel()
	assert.Equal(t, DefaultDir, NewFileStore("").Dir(), "пустой путь — папка по умолчанию")
	assert.Equal(t, "custom", NewFileStore("custom").Dir())
}

// ------------------------------- Save ---------------------------------

func TestFileStore_Save_NewArtifact(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	store := NewFileStore(dir)

	require.NoError(t, store.Save(testutil.NewArtifact()))

	path := filepath.Join(dir, "test_001.md")
	require.FileExists(t, path)
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	text := string(data)
	assert.True(t, strings.HasPrefix(text, "---\n"))
	assert.Contains(t, text, "id: test_001\n")
	assert.Contains(t, text, "type: epic\n")
	assert.Contains(t, text, "status: draft\n")
	assert.Contains(t, text, "title: Test Epic\n")
	assert.Contains(t, text, "author: test-user\n")
	assert.Contains(t, text, "# Test Epic")
}

func TestFileStore_Save_Overwrite(t *testing.T) {
	t.Parallel()
	store := NewFileStore(t.TempDir())
	require.NoError(t, store.Save(testutil.NewArtifact()))
	require.NoError(t, store.Save(testutil.NewArtifact(testutil.WithContent("новое тело"), testutil.WithStatus(domain.Review))))

	loaded, err := store.Load("test_001")
	require.NoError(t, err)
	assert.Equal(t, "новое тело", loaded.Content)
	assert.Equal(t, domain.Review, loaded.Status)

	assert.Len(t, mdFiles(t, store.Dir()), 1, "перезапись не плодит файлы")
}

func TestFileStore_Save_CreatesNestedDirectories(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "a", "b", ".workplace")
	require.NoError(t, NewFileStore(dir).Save(testutil.NewArtifact()))
	assert.FileExists(t, filepath.Join(dir, "test_001.md"))
}

func TestFileStore_Save_Errors(t *testing.T) {
	t.Parallel()

	t.Run("nil-артефакт", func(t *testing.T) {
		t.Parallel()
		assert.Error(t, NewFileStore(t.TempDir()).Save(nil))
	})

	invalid := []struct {
		name string
		opt  func(*domain.Artifact)
	}{
		{"пустой ID", testutil.WithID("")},
		{"пустой заголовок", testutil.WithTitle("")},
		{"неизвестный тип", testutil.WithType("bug")},
		{"неизвестный статус", testutil.WithStatus("done")},
	}
	for _, tt := range invalid {
		tt := tt
		t.Run("невалидный артефакт: "+tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			require.Error(t, NewFileStore(dir).Save(testutil.NewArtifact(tt.opt)))
			entries, _ := os.ReadDir(dir)
			assert.Empty(t, entries, "файл не создаётся")
		})
	}

	t.Run("папка хранилища — файл", func(t *testing.T) {
		t.Parallel()
		blocker := filepath.Join(t.TempDir(), "occupied")
		require.NoError(t, os.WriteFile(blocker, []byte("x"), 0o644))
		err := NewFileStore(blocker).Save(testutil.NewArtifact())
		require.Error(t, err)
		assert.Contains(t, err.Error(), "создание папки")
	})

	t.Run("на месте файла артефакта — каталог", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		require.NoError(t, os.Mkdir(filepath.Join(dir, "test_001.md"), 0o755))
		err := NewFileStore(dir).Save(testutil.NewArtifact())
		require.Error(t, err)
		assert.Contains(t, err.Error(), "запись файла")
	})
}

// TestFileStore_Save_FormatInjection — значения с переводами строк не могут
// подменить служебные поля front-matter, а ключи метаданных проверяются.
func TestFileStore_Save_FormatInjection(t *testing.T) {
	t.Parallel()

	t.Run("перевод строки в заголовке", func(t *testing.T) {
		t.Parallel()
		store := NewFileStore(t.TempDir())
		require.NoError(t, store.Save(testutil.NewArtifact(testutil.WithTitle("Заголовок\nstatus: approved"))))
		loaded, err := store.Load("test_001")
		require.NoError(t, err)
		assert.Equal(t, domain.Draft, loaded.Status, "статус не подменён")
		assert.Equal(t, "Заголовок status: approved", loaded.Title)
	})

	t.Run("перевод строки в значении метаданных", func(t *testing.T) {
		t.Parallel()
		store := NewFileStore(t.TempDir())
		art := testutil.NewArtifact(testutil.WithMetadata(map[string]string{"note": "a\r\nstatus: approved"}))
		require.NoError(t, store.Save(art))
		loaded, err := store.Load("test_001")
		require.NoError(t, err)
		assert.Equal(t, domain.Draft, loaded.Status)
		assert.Equal(t, "a status: approved", loaded.Metadata["note"])
	})

	badKeys := map[string]string{
		"служебный ключ id":     "id",
		"служебный ключ status": "status",
		"служебный ключ title":  "title",
		"служебный ключ type":   "type",
		"пустой ключ":           "  ",
		"двоеточие в ключе":     "a:b",
		"перевод строки":        "a\nb",
	}
	for name, key := range badKeys {
		key := key
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			err := NewFileStore(dir).Save(testutil.NewArtifact(testutil.WithMetadata(map[string]string{key: "v"})))
			require.Error(t, err)
			entries, _ := os.ReadDir(dir)
			assert.Empty(t, entries)
		})
	}
}

// TestFileStore_Save_PathTraversal — идентификатор с разделителями не
// выводит файл за пределы папки хранилища.
func TestFileStore_Save_PathTraversal(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	dir := filepath.Join(parent, "store")
	store := NewFileStore(dir)

	require.NoError(t, store.Save(testutil.NewArtifact(testutil.WithID("../../evil"))))

	files := mdFiles(t, dir)
	require.Len(t, files, 1)
	assert.Equal(t, "______evil.md", files[0])
	assert.NoFileExists(t, filepath.Join(parent, "evil.md"))
}

// TestFileStore_RoundTrip — все валидные фикстуры переживают
// «загрузка → сохранение → загрузка» без потерь.
func TestFileStore_RoundTrip(t *testing.T) {
	t.Parallel()
	fixtures := map[string]string{
		"valid_epic.md":         "epic_001",
		"valid_requirements.md": "req_001",
		"valid_architecture.md": "arch_001",
		"valid_story.md":        "story_001",
		"special_chars.md":      "epic_special",
	}
	for fixture, id := range fixtures {
		fixture, id := fixture, id
		t.Run(fixture, func(t *testing.T) {
			t.Parallel()
			store := NewFileStore(t.TempDir())
			putFixture(t, store.Dir(), fixture, id)

			first, err := store.Load(id)
			require.NoError(t, err)
			require.NoError(t, store.Save(first))
			second, err := store.Load(id)
			require.NoError(t, err)

			assert.Equal(t, first, second)
			assert.Equal(t, id, second.ID)
		})
	}
}

// TestFileStore_LargeArtifact — артефакт в мегабайт сохраняется и читается.
func TestFileStore_LargeArtifact(t *testing.T) {
	t.Parallel()
	store := NewFileStore(t.TempDir())
	big := testutil.LargeContent(1024)
	require.NoError(t, store.Save(testutil.NewArtifact(testutil.WithContent(big))))

	loaded, err := store.Load("test_001")
	require.NoError(t, err)
	assert.Equal(t, strings.TrimSpace(big), strings.TrimSpace(loaded.Content))
	assert.GreaterOrEqual(t, len(loaded.Content), 1024*1024)
}

// ------------------------------- Load ---------------------------------

func TestFileStore_Load_Fixtures(t *testing.T) {
	t.Parallel()
	store := NewFileStore(t.TempDir())
	putFixture(t, store.Dir(), "valid_epic.md", "epic_001")

	a, err := store.Load("epic_001")

	require.NoError(t, err)
	assert.Equal(t, "epic_001", a.ID)
	assert.Equal(t, domain.Epic, a.Type)
	assert.Equal(t, domain.Draft, a.Status)
	assert.Equal(t, "Система авторизации", a.Title)
	assert.Equal(t, "test-user", a.Metadata["author"])
	assert.Equal(t, "high", a.Metadata["priority"])
	assert.Contains(t, a.Content, "# Эпик: Система авторизации")
}

func TestFileStore_Load_SpecialChars(t *testing.T) {
	t.Parallel()
	store := NewFileStore(t.TempDir())
	putFixture(t, store.Dir(), "special_chars.md", "epic_special")

	a, err := store.Load("epic_special")

	require.NoError(t, err)
	assert.Equal(t, "Эпик: «кавычки», двоеточия # и юникод ✓", a.Title)
	assert.Equal(t, "значение: с двоеточием", a.Metadata["note"])
	assert.Equal(t, domain.Review, a.Status)
	assert.Contains(t, a.Content, "---", "разделитель в теле не ломает разбор")
	assert.Contains(t, a.Content, "«после»")
}

func TestFileStore_Load_Errors(t *testing.T) {
	t.Parallel()

	t.Run("несуществующий артефакт", func(t *testing.T) {
		t.Parallel()
		_, err := NewFileStore(t.TempDir()).Load("нет")
		require.Error(t, err)
		assert.ErrorIs(t, err, ErrNotFound)
	})

	t.Run("папка хранилища не создана", func(t *testing.T) {
		t.Parallel()
		_, err := NewFileStore(filepath.Join(t.TempDir(), "нет")).Load("x")
		assert.ErrorIs(t, err, ErrNotFound)
	})

	t.Run("на месте файла — каталог (ошибка чтения, не NotFound)", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		require.NoError(t, os.Mkdir(filepath.Join(dir, "x.md"), 0o755))
		_, err := NewFileStore(dir).Load("x")
		require.Error(t, err)
		assert.False(t, errors.Is(err, ErrNotFound))
		assert.Contains(t, err.Error(), "чтение файла")
	})

	broken := []struct {
		fixture string
		want    string
	}{
		{"invalid_yaml.md", "key: value"},
		{"missing_frontmatter.md", "front-matter"},
		{"unclosed_frontmatter.md", "незакрытый"},
		{"missing_title.md", "заголовок"},
	}
	for _, tt := range broken {
		tt := tt
		t.Run("битая фикстура "+tt.fixture, func(t *testing.T) {
			t.Parallel()
			store := NewFileStore(t.TempDir())
			putFixture(t, store.Dir(), tt.fixture, "bad")
			_, err := store.Load("bad")
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.want)
			assert.Contains(t, err.Error(), "парсинг")
		})
	}
}

// ------------------------------- ParseArtifact ------------------------

func TestParseArtifact_Table(t *testing.T) {
	t.Parallel()
	const head = "---\nid: a1\ntype: story\nstatus: approved\ntitle: Заголовок\n"
	tests := []struct {
		name    string
		input   string
		wantErr string
		check   func(t *testing.T, a *domain.Artifact)
	}{
		{name: "минимально валидный", input: head + "---\n", check: func(t *testing.T, a *domain.Artifact) {
			assert.Equal(t, domain.ArtifactStory, a.Type)
			assert.Equal(t, domain.Approved, a.Status)
			assert.Empty(t, a.Content)
			assert.Empty(t, a.Metadata)
		}},
		{name: "лишние поля — в метаданные", input: head + "extra_field: value\nversion: '3'\n---\nТело", check: func(t *testing.T, a *domain.Artifact) {
			assert.Equal(t, "value", a.Metadata["extra_field"])
			assert.Equal(t, "3", a.Metadata["version"])
			assert.Equal(t, "Тело", a.Content)
		}},
		{name: "комментарии и пустые строки во front-matter", input: head + "# комментарий\n\n---\nТело", check: func(t *testing.T, a *domain.Artifact) {
			assert.Empty(t, a.Metadata)
		}},
		{name: "CRLF", input: strings.ReplaceAll(head+"---\n\nТело\n", "\n", "\r\n"), check: func(t *testing.T, a *domain.Artifact) {
			assert.Equal(t, "a1", a.ID)
			assert.Equal(t, "Заголовок", a.Title)
			assert.NotContains(t, a.Content, "\r")
		}},
		{name: "кавычки снимаются парами", input: "---\nid: a1\ntype: epic\nstatus: draft\ntitle: \"В кавычках\"\nq: \"непарная\n---\n", check: func(t *testing.T, a *domain.Artifact) {
			assert.Equal(t, "В кавычках", a.Title)
			assert.Equal(t, "\"непарная", a.Metadata["q"])
		}},
		{name: "нет поля id", input: "---\ntype: epic\nstatus: draft\ntitle: T\n---\n", wantErr: "пустой ID"},
		{name: "нет поля type", input: "---\nid: a\nstatus: draft\ntitle: T\n---\n", wantErr: "тип"},
		{name: "нет поля status", input: "---\nid: a\ntype: epic\ntitle: T\n---\n", wantErr: "статус"},
		{name: "неизвестный тип", input: "---\nid: a\ntype: bug\nstatus: draft\ntitle: T\n---\n", wantErr: "тип"},
		{name: "пустой файл", input: "", wantErr: "front-matter"},
		{name: "только разделитель", input: "---\n", wantErr: "незакрытый"},
		{name: "строка без двоеточия", input: "---\nid: a\nмусор\n---\n", wantErr: "key: value"},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			a, err := ParseArtifact([]byte(tt.input))
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}
			require.NoError(t, err)
			tt.check(t, a)
		})
	}
}

func TestMarshalArtifact_Deterministic(t *testing.T) {
	t.Parallel()
	a := testutil.NewArtifact(testutil.WithMetadata(map[string]string{"z": "1", "a": "2", "m": "3"}))
	first, err := MarshalArtifact(a)
	require.NoError(t, err)
	for i := 0; i < 5; i++ {
		again, err := MarshalArtifact(a)
		require.NoError(t, err)
		assert.Equal(t, string(first), string(again))
	}
	text := string(first)
	assert.Less(t, strings.Index(text, "a: 2"), strings.Index(text, "m: 3"))
	assert.Less(t, strings.Index(text, "m: 3"), strings.Index(text, "z: 1"))

	_, err = MarshalArtifact(nil)
	assert.Error(t, err)

	empty, err := MarshalArtifact(testutil.NewArtifact(testutil.WithContent("  \n")))
	require.NoError(t, err)
	assert.True(t, strings.HasSuffix(string(empty), "---\n"), "пустое тело — без хвоста")
}

// ------------------------------- UpdateStatus -------------------------

func TestFileStore_UpdateStatus(t *testing.T) {
	t.Parallel()

	t.Run("все допустимые статусы", func(t *testing.T) {
		t.Parallel()
		store := NewFileStore(t.TempDir())
		require.NoError(t, store.Save(testutil.NewArtifact()))
		for _, st := range domain.AllStatuses {
			require.NoError(t, store.UpdateStatus("test_001", st))
			a, err := store.Load("test_001")
			require.NoError(t, err)
			assert.Equal(t, st, a.Status)
			assert.Equal(t, "Test Epic", a.Title, "прочие поля сохраняются")
			assert.Equal(t, "test-user", a.Metadata["author"])
		}
	})

	t.Run("несуществующий артефакт", func(t *testing.T) {
		t.Parallel()
		err := NewFileStore(t.TempDir()).UpdateStatus("нет", domain.Approved)
		assert.ErrorIs(t, err, ErrNotFound)
	})

	t.Run("неизвестный статус не портит файл", func(t *testing.T) {
		t.Parallel()
		store := NewFileStore(t.TempDir())
		require.NoError(t, store.Save(testutil.NewArtifact()))
		require.Error(t, store.UpdateStatus("test_001", "done"))
		a, err := store.Load("test_001")
		require.NoError(t, err)
		assert.Equal(t, domain.Draft, a.Status)
	})

	t.Run("параллельные обновления разных артефактов", func(t *testing.T) {
		t.Parallel()
		store := NewFileStore(t.TempDir())
		ids := []string{"a", "b", "c", "d", "e"}
		for _, id := range ids {
			require.NoError(t, store.Save(testutil.NewArtifact(testutil.WithID(id))))
		}
		var wg sync.WaitGroup
		for _, id := range ids {
			wg.Add(1)
			go func(id string) {
				defer wg.Done()
				assert.NoError(t, store.UpdateStatus(id, domain.Approved))
			}(id)
		}
		wg.Wait()
		for _, id := range ids {
			a, err := store.Load(id)
			require.NoError(t, err)
			assert.Equal(t, domain.Approved, a.Status)
		}
	})
}

// ------------------------------- ListByStage --------------------------

func TestFileStore_ListByStage(t *testing.T) {
	t.Parallel()

	t.Run("фильтр по этапу и сортировка по ID", func(t *testing.T) {
		t.Parallel()
		store := NewFileStore(t.TempDir())
		for _, a := range []*domain.Artifact{
			testutil.NewArtifact(testutil.WithID("epic_b")),
			testutil.NewArtifact(testutil.WithID("epic_a")),
			testutil.NewArtifact(testutil.WithID("req_1"), testutil.WithType(domain.Requirement)),
			testutil.NewArtifact(testutil.WithID("story_1"), testutil.WithType(domain.ArtifactStory)),
		} {
			require.NoError(t, store.Save(a))
		}

		epics, err := store.ListByStage(domain.StageEpic)
		require.NoError(t, err)
		require.Len(t, epics, 2)
		assert.Equal(t, "epic_a", epics[0].ID)
		assert.Equal(t, "epic_b", epics[1].ID)

		reqs, err := store.ListByStage(domain.StageRequirements)
		require.NoError(t, err)
		assert.Len(t, reqs, 1)

		none, err := store.ListByStage(domain.StageBuild)
		require.NoError(t, err)
		assert.Empty(t, none)
	})

	t.Run("папка не создана", func(t *testing.T) {
		t.Parallel()
		list, err := NewFileStore(filepath.Join(t.TempDir(), "нет")).ListByStage(domain.StageEpic)
		require.NoError(t, err)
		assert.Empty(t, list)
	})

	t.Run("не-Markdown файлы и подкаталоги пропускаются", func(t *testing.T) {
		t.Parallel()
		store := NewFileStore(t.TempDir())
		require.NoError(t, store.Save(testutil.NewArtifact()))
		require.NoError(t, os.WriteFile(filepath.Join(store.Dir(), "notes.txt"), []byte("x"), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(store.Dir(), "config.yaml"), []byte("a: b"), 0o644))
		require.NoError(t, os.Mkdir(filepath.Join(store.Dir(), "dir.md"), 0o755))

		list, err := store.ListByStage(domain.StageEpic)
		require.NoError(t, err)
		assert.Len(t, list, 1)
	})

	t.Run("битый файл прерывает список с понятной ошибкой", func(t *testing.T) {
		t.Parallel()
		store := NewFileStore(t.TempDir())
		require.NoError(t, store.Save(testutil.NewArtifact()))
		putFixture(t, store.Dir(), "invalid_yaml.md", "broken")

		_, err := store.ListByStage(domain.StageEpic)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "broken.md")
	})

	t.Run("папка хранилища — файл", func(t *testing.T) {
		t.Parallel()
		blocker := filepath.Join(t.TempDir(), "file")
		require.NoError(t, os.WriteFile(blocker, []byte("x"), 0o644))
		_, err := NewFileStore(blocker).ListByStage(domain.StageEpic)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "чтение папки")
	})

	t.Run("все фикстуры по своим этапам", func(t *testing.T) {
		t.Parallel()
		store := NewFileStore(t.TempDir())
		putFixture(t, store.Dir(), "valid_epic.md", "epic_001")
		putFixture(t, store.Dir(), "valid_requirements.md", "req_001")
		putFixture(t, store.Dir(), "valid_architecture.md", "arch_001")
		putFixture(t, store.Dir(), "valid_story.md", "story_001")

		for stage, id := range map[domain.Stage]string{
			domain.StageEpic: "epic_001", domain.StageRequirements: "req_001",
			domain.StageArchitecture: "arch_001", domain.StageStories: "story_001",
		} {
			list, err := store.ListByStage(stage)
			require.NoError(t, err, stage)
			require.Len(t, list, 1, stage)
			assert.Equal(t, id, list[0].ID)
		}
	})
}

// mdFiles возвращает имена *.md в каталоге (служебные *.md.lock игнорируются).
func mdFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	var out []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".md") {
			out = append(out, e.Name())
		}
	}
	return out
}
