// Тесты ограничения среза fileList до чтения содержимого файлов
// (maxFilesToScan / ContextOptions.MaxFilesToScan): на репозиториях с
// десятками тысяч файлов содержимое не должно читаться в память целиком —
// в срез попадают сначала упомянутые в истории файлы, затем остальные
// по алфавиту, но не более предела. Логика приоритетов ранжирования
// и truncatePartsWith не меняется.
package app

import (
	"fmt"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// scanLimitDir — директория с n маленькими .go-файлами (file_000.go …).
func scanLimitDir(t *testing.T, n int) string {
	t.Helper()
	dir := t.TempDir()
	for i := 0; i < n; i++ {
		writeFile(t, dir, fmt.Sprintf("file_%03d.go", i), "package main\n")
	}
	return dir
}

// TestContextBuilder_ScanLimitCapsFileList — fileList ограничен
// ContextOptions.MaxFilesToScan: в отчёте не больше предела файлов,
// упомянутый в истории идёт первым (даже если он последний по алфавиту),
// остальные — по алфавиту.
func TestContextBuilder_ScanLimitCapsFileList(t *testing.T) {
	dir := scanLimitDir(t, 50)

	// file_049.go — последний по алфавиту, но упомянут в истории.
	store := &benchContextStore{arts: []*domain.Artifact{{
		ID:      "story_001",
		Type:    domain.ArtifactStory,
		Title:   "История",
		Status:  domain.Draft,
		Content: "Измени file_049.go.",
	}}}

	t.Run("предел из ContextOptions", func(t *testing.T) {
		b := NewContextBuilder(store)
		b.SetSourceDir(dir)

		_, err := b.BuildForStory("story_001", ContextOptions{MaxTokens: 100000, MaxFilesToScan: 5})
		require.NoError(t, err)

		rep := b.LastReport()
		require.Len(t, rep.Files, 5, "fileList обрезан до MaxFilesToScan")
		assert.Equal(t, "file_049.go", rep.Files[0].Path, "упомянутый файл — первый")
		assert.True(t, rep.Files[0].Relevant)
		assert.Equal(t, []string{"file_049.go", "file_000.go", "file_001.go", "file_002.go", "file_003.go"},
			[]string{rep.Files[0].Path, rep.Files[1].Path, rep.Files[2].Path, rep.Files[3].Path, rep.Files[4].Path},
			"остальные — по алфавиту")
	})

	t.Run("значение по умолчанию", func(t *testing.T) {
		b := NewContextBuilder(store)
		b.SetSourceDir(dir)

		_, err := b.BuildForStory("story_001", ContextOptions{MaxTokens: 100000})
		require.NoError(t, err)

		// maxFilesToScan (2000) > maxContextFiles (20): fileList
		// ограничен прежним максимумом файлов контекста.
		rep := b.LastReport()
		require.Len(t, rep.Files, maxContextFiles)
		assert.Equal(t, "file_049.go", rep.Files[0].Path)
		assert.True(t, rep.Files[0].Relevant)
	})
}

// TestRankFilesInWithLimit — юнит-проверка ранжирования с пределом:
// порядок приоритетов (упоминания → алфавит) сохраняется, хвост
// отбрасывается; scanLimit ≤ 0 → maxFilesToScan.
func TestRankFilesInWithLimit(t *testing.T) {
	dir := scanLimitDir(t, 40)
	b := NewContextBuilder(&benchContextStore{})

	t.Run("предел применяется после ранжирования", func(t *testing.T) {
		ranked := b.rankFilesInWithLimit(dir, "См. file_039.go.", 7)
		require.Len(t, ranked, 7)

		assert.True(t, ranked[0].relevant)
		assert.Equal(t, filepath.Join(dir, "file_039.go"), ranked[0].path)
		for i, f := range ranked[1:] {
			assert.False(t, f.relevant)
			assert.Equal(t, fmt.Sprintf("file_%03d.go", i), filepath.Base(f.path),
				"остальные по алфавиту")
		}
	})

	t.Run("scanLimit <= 0 — дефолт maxFilesToScan", func(t *testing.T) {
		ranked := b.rankFilesInWithLimit(dir, "", 0)
		require.Len(t, ranked, min(maxContextFiles, maxFilesToScan))
		assert.Equal(t, "file_000.go", filepath.Base(ranked[0].path))
	})

	t.Run("пустая директория и без упоминаний", func(t *testing.T) {
		assert.Empty(t, b.rankFilesInWithLimit("", "x.go", 10))

		all := b.rankFilesInWithLimit(dir, "без упоминаний", 100)
		require.Len(t, all, maxContextFiles) // прежний потолок maxContextFiles
		for _, f := range all {
			assert.False(t, f.relevant)
		}
	})
}

// TestRankFilesInLegacyBehaviour — обёртка rankFilesIn (режим «Сталкер»)
// сохраняет прежнее поведение: тот же порядок и потолок maxContextFiles.
func TestRankFilesInLegacyBehaviour(t *testing.T) {
	dir := scanLimitDir(t, 30)
	b := NewContextBuilder(&benchContextStore{})

	legacy := b.rankFilesIn(dir, "См. file_029.go.")
	limited := b.rankFilesInWithLimit(dir, "См. file_029.go.", maxFilesToScan)

	require.Len(t, legacy, maxContextFiles)
	assert.Equal(t, legacy, limited, "при дефолтном пределе поведение идентично")
	assert.True(t, legacy[0].relevant)
	assert.Equal(t, "file_029.go", filepath.Base(legacy[0].path))
}
