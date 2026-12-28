// Тесты оптимизации ListByStage: извлечение этапа из головы файла
// (front-matter) через headStage без полного парсинга тела и fallback
// на полный Load для битых/необычных файлов.
package storage

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/testutil"
)

// TestFileStore_HeadStage — разбор этапа по голове файла: обычный случай,
// кавычки, CRLF, неизвестный тип и все fallback-случаи.
func TestFileStore_HeadStage(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write := func(name, content string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
		return path
	}

	const epicBody = "---\nid: e1\ntype: epic\nstatus: draft\ntitle: T\n---\n\n# Тело\n"

	tests := []struct {
		name      string
		file      string
		wantStage domain.Stage
		wantOK    bool
	}{
		{"обычный эпик", write("epic.md", epicBody), domain.StageEpic, true},
		{"тип в кавычках",
			write("story.md", "---\nid: s1\ntype: \"story\"\nstatus: draft\ntitle: T\n---\n"),
			domain.StageStories, true},
		{"CRLF",
			write("crlf.md", strings.ReplaceAll(epicBody, "\n", "\r\n")),
			domain.StageEpic, true},
		{"комментарии и пустые строки во front-matter",
			write("comments.md", "---\nid: r1\n# комментарий\n\ntype: requirement\nstatus: draft\ntitle: T\n---\n"),
			domain.StageRequirements, true},
		{"неизвестный тип — этап пустой (ни одному не равен)",
			write("bug.md", "---\nid: b1\ntype: bug\nstatus: draft\ntitle: T\n---\n"),
			domain.Stage(""), true},
		{"без front-matter — fallback", write("plain.md", "# Просто Markdown\n"), domain.Stage(""), false},
		{"незакрытый front-matter — fallback",
			write("unclosed.md", "---\nid: x\ntype: epic\nstatus: draft\n"), domain.Stage(""), false},
		{"строка без двоеточия после type — строгий разбор, fallback",
			write("broken.md", "---\nid: x\ntype: epic\nмусор\n---\n"), domain.Stage(""), false},
		{"нет поля type — fallback (полный разбор решит)",
			write("notype.md", "---\nid: x\nstatus: draft\ntitle: T\n---\n"), domain.Stage(""), false},
	}

	store := NewFileStore(dir)
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			stage, ok := store.headStage(tt.file)
			assert.Equal(t, tt.wantOK, ok)
			if ok {
				assert.Equal(t, tt.wantStage, stage)
			}
		})
	}
}

// TestFileStore_HeadStage_FrontMatterBeyondLimit — закрывающий разделитель
// за пределами frontMatterScanLimit: headStage отказывается (fallback),
// но ListByStage всё равно находит артефакт через полный Load.
func TestFileStore_HeadStage_FrontMatterBeyondLimit(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	store := NewFileStore(dir)

	var b strings.Builder
	b.WriteString("---\nid: x1\ntitle: X1\nstatus: draft\n")
	for i := 0; b.Len() < frontMatterScanLimit+64; i++ {
		fmt.Fprintf(&b, "meta_%d: %s\n", i, strings.Repeat("v", 50))
	}
	b.WriteString("type: epic\n---\n\n# Тело\n")

	path := filepath.Join(dir, "x1.md")
	require.NoError(t, os.WriteFile(path, []byte(b.String()), 0o644))

	_, ok := store.headStage(path)
	assert.False(t, ok, "front-matter длиннее лимита — headStage уступает месту полному разбору")

	// Fallback в ListByStage находит артефакт.
	list, err := store.ListByStage(domain.StageEpic)
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Equal(t, "x1", list[0].ID)
}

// TestFileStore_ListByStage_OtherStagesSkipped — мегабайтный артефакт
// чужого этапа не мешает фильтру: возвращается только совпавший этап.
func TestFileStore_ListByStage_OtherStagesSkipped(t *testing.T) {
	t.Parallel()
	store := NewFileStore(t.TempDir())

	require.NoError(t, store.Save(testutil.NewArtifact(
		testutil.WithID("req_big"),
		testutil.WithType(domain.Requirement),
		testutil.WithContent(testutil.LargeContent(512)), // ~0.5 MB тела
	)))
	require.NoError(t, store.Save(testutil.NewArtifact(
		testutil.WithID("req_small"),
		testutil.WithType(domain.Requirement),
	)))
	require.NoError(t, store.Save(testutil.NewArtifact(testutil.WithID("epic_001"))))

	epics, err := store.ListByStage(domain.StageEpic)
	require.NoError(t, err)
	require.Len(t, epics, 1)
	assert.Equal(t, "epic_001", epics[0].ID)

	reqs, err := store.ListByStage(domain.StageRequirements)
	require.NoError(t, err)
	require.Len(t, reqs, 2)
	assert.Equal(t, "req_big", reqs[0].ID) // сортировка по ID сохранена
}

// TestFileStore_HeadFrontMatterErrors — ошибки открытия и чтения головы:
// отсутствующий файл и каталог вместо файла дают fallback (ok == false).
func TestFileStore_HeadFrontMatterErrors(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := NewFileStore(dir)

	// Файл не существует — ошибка открытия.
	fields, ok := s.headFrontMatter(filepath.Join(dir, "missing.md"))
	assert.Nil(t, fields)
	assert.False(t, ok)

	// Каталог вместо файла — ошибка чтения.
	fields, ok = s.headFrontMatter(dir)
	assert.Nil(t, fields)
	assert.False(t, ok)
}
