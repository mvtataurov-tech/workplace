package parser

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestASTAnalyzer_SkipDirs — файлы внутри мусорных директорий
// (node_modules, vendor, .git, dist, build, __pycache__) не должны попадать
// в ProjectMap: обход возвращает filepath.SkipDir и рекурсию в них не спускает.
func TestASTAnalyzer_SkipDirs(t *testing.T) {
	dir := t.TempDir()

	writeGoFile := func(relPath, src string) {
		t.Helper()
		full := filepath.Join(dir, filepath.FromSlash(relPath))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(t, os.WriteFile(full, []byte(src), 0o644))
	}

	// Единственный «полезный» файл — в корне.
	writeGoFile("root.go", "package main\n\nfunc Root() {}\n")

	// Мусорные директории с валидным Go-кодом: если обход в них спустится,
	// файлы попадут в карту и тест упадёт.
	junkFiles := []string{
		"node_modules/dep.go",
		"vendor/lib.go",
		".git/hooks.go",
		"dist/bundle.go",
		"build/out.go",
		"__pycache__/cached.go",
	}
	for _, rel := range junkFiles {
		writeGoFile(rel, "package junk\n\nfunc Junk() {}\n")
	}

	g := NewGoAnalyzer()
	pmap, err := g.AnalyzeDir(dir, nil)
	require.NoError(t, err)

	// В карте ровно один файл — root.go.
	assert.Len(t, pmap.Files, 1, "в ProjectMap должен попасть только root.go")
	for path := range pmap.Files {
		assert.Equal(t, "root.go", filepath.Base(path))
	}

	// Ни один путь не содержит мусорную директорию.
	junkSet := []string{"node_modules", "vendor", ".git", "dist", "build", "__pycache__"}
	for path := range pmap.Files {
		for _, junk := range junkSet {
			assert.NotContains(t, filepath.ToSlash(path), "/"+junk+"/",
				"путь %q не должен проходить через %s", path, junk)
		}
	}
}
