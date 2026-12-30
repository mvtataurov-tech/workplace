// Тесты DependencyAnalyzer / RegexDependencyAnalyzer: извлечение и
// разрешение импортов Go, Python и JS/TS, кэш по отпечатку файла,
// graceful degradation и BFS-разворачивание expandDependencies.
package app

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// stubDepAnalyzer — управляемый DependencyAnalyzer для тестов BFS:
// карта deps (путь → зависимости) и errs (путь → ошибка), calls — журнал.
type stubDepAnalyzer struct {
	deps  map[string][]string
	errs  map[string]error
	calls []string // порядок проанализированных файлов
}

func (s *stubDepAnalyzer) ExtractDependencies(filePath string) ([]string, error) {
	s.calls = append(s.calls, filepath.Clean(filePath))
	if err, ok := s.errs[filepath.Clean(filePath)]; ok {
		return nil, err
	}
	return s.deps[filepath.Clean(filePath)], nil
}

// --- Go ------------------------------------------------------------------------

func TestRegexDependencyAnalyzerGo(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "go.mod", "module example.com/proj\n\ngo 1.26\n")
	writeFile(t, dir, "main.go", `package main

import (
	"fmt"

	"example.com/proj/internal/auth"
	"./local"
)

func main() { fmt.Println(auth.Login()) }
`)
	writeFile(t, dir, "internal/auth/auth.go", "package auth\n\nfunc Login() string { return \"ok\" }\n")
	writeFile(t, dir, "local/local.go", "package local\n\nfunc Helper() {}\n")

	a := NewRegexDependencyAnalyzer(dir)
	deps, err := a.ExtractDependencies(filepath.Join(dir, "main.go"))
	require.NoError(t, err)

	// fmt — стандартная библиотека (не разрешается), остальное — файлы проекта.
	assert.Equal(t, []string{
		filepath.Join(dir, "internal", "auth", "auth.go"),
		filepath.Join(dir, "local", "local.go"),
	}, deps)
}

func TestRegexDependencyAnalyzerGoSingleImport(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "go.mod", "module example.com/proj\n")
	writeFile(t, dir, "main.go", "package main\n\nimport \"example.com/proj/util\"\n\nfunc main() {}\n")
	writeFile(t, dir, "util/util.go", "package util\n")

	a := NewRegexDependencyAnalyzer(dir)
	deps, err := a.ExtractDependencies(filepath.Join(dir, "main.go"))
	require.NoError(t, err)
	assert.Equal(t, []string{filepath.Join(dir, "util", "util.go")}, deps)
}

func TestRegexDependencyAnalyzerGoStdlibOnly(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "go.mod", "module example.com/proj\n")
	writeFile(t, dir, "main.go", "package main\n\nimport (\n\t\"fmt\"\n\t\"os\"\n)\n\nfunc main() { _ = os.Args }\n")

	a := NewRegexDependencyAnalyzer(dir)
	deps, err := a.ExtractDependencies(filepath.Join(dir, "main.go"))
	require.NoError(t, err)
	assert.Empty(t, deps, "стандартная библиотека не разрешается в файлы проекта")
}

func TestRegexDependencyAnalyzerGoNoGoMod(t *testing.T) {
	// Без go.mod абсолютные импорты неразрешимы, относительный — работает.
	dir := t.TempDir()
	writeFile(t, dir, "main.go", "package main\n\nimport (\n\t\"fmt\"\n\t\"./local\"\n)\n\nfunc main() { _ = fmt.Sprint; local.Helper() }\n")
	writeFile(t, dir, "local/local.go", "package local\n\nfunc Helper() {}\n")

	a := NewRegexDependencyAnalyzer(dir)
	deps, err := a.ExtractDependencies(filepath.Join(dir, "main.go"))
	require.NoError(t, err)
	assert.Equal(t, []string{filepath.Join(dir, "local", "local.go")}, deps)
}

// --- Python ---------------------------------------------------------------------

func TestRegexDependencyAnalyzerPython(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "main.py", "import os, sys\n\nfrom pkg.util import helper\nfrom pkg import other\n")
	writeFile(t, dir, "pkg/__init__.py", "# pkg\n")
	writeFile(t, dir, "pkg/util.py", "def helper():\n    pass\n")

	a := NewRegexDependencyAnalyzer(dir)
	deps, err := a.ExtractDependencies(filepath.Join(dir, "main.py"))
	require.NoError(t, err)

	// os/sys — стандартная библиотека; pkg → __init__.py; pkg.util → util.py.
	assert.Equal(t, []string{
		filepath.Join(dir, "pkg", "__init__.py"),
		filepath.Join(dir, "pkg", "util.py"),
	}, deps)
}

func TestRegexDependencyAnalyzerPythonRelative(t *testing.T) {
	// from ..util import x — два уровня вверх от каталога файла.
	dir := t.TempDir()
	writeFile(t, dir, "pkg/util.py", "value = 1\n")
	writeFile(t, dir, "pkg/sub/deep.py", "from ..util import value\n\nprint(value)\n")

	a := NewRegexDependencyAnalyzer(dir)
	deps, err := a.ExtractDependencies(filepath.Join(dir, "pkg", "sub", "deep.py"))
	require.NoError(t, err)
	assert.Equal(t, []string{filepath.Join(dir, "pkg", "util.py")}, deps)
}

// --- JS/TS -----------------------------------------------------------------------

func TestRegexDependencyAnalyzerJS(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "index.js", `import helper from "./lib/helper";
import React from "react";
const fsx = require("./lib/fsx.ts");
import "./styles.css";
export {t} from "./types";
`)
	writeFile(t, dir, "lib/helper.js", "export default function helper() {}\n")
	writeFile(t, dir, "lib/fsx.ts", "export const fsx = 1;\n")
	writeFile(t, dir, "types/index.ts", "export type t = number;\n")

	a := NewRegexDependencyAnalyzer(dir)
	deps, err := a.ExtractDependencies(filepath.Join(dir, "index.js"))
	require.NoError(t, err)

	// react — bare-спецификатор (node_modules); styles.css — разрешение
	// не найдено; остальное разрешено (с расширением и через index-файл).
	assert.Equal(t, []string{
		filepath.Join(dir, "lib", "fsx.ts"),
		filepath.Join(dir, "lib", "helper.js"),
		filepath.Join(dir, "types", "index.ts"),
	}, deps)
}

// --- Общие случаи ----------------------------------------------------------------

func TestRegexDependencyAnalyzerUnknownLanguage(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "notes.txt", "import x from \"./y\"\n")
	writeFile(t, dir, "y.ts", "export const x = 1;\n")

	a := NewRegexDependencyAnalyzer(dir)
	imports, err := a.ExtractImports(filepath.Join(dir, "notes.txt"))
	require.NoError(t, err)
	assert.Empty(t, imports)

	deps, err := a.ExtractDependencies(filepath.Join(dir, "notes.txt"))
	require.NoError(t, err)
	assert.Empty(t, deps, "неизвестный язык — nil, nil (без ошибки)")
}

func TestRegexDependencyAnalyzerErrors(t *testing.T) {
	dir := t.TempDir()
	a := NewRegexDependencyAnalyzer(dir)

	_, err := a.ExtractDependencies(filepath.Join(dir, "missing.go"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "missing.go")

	_, err = a.ExtractImports(filepath.Join(dir, "missing.go"))
	assert.Error(t, err)
}

func TestRegexDependencyAnalyzerCacheInvalidation(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "go.mod", "module example.com/proj\n")
	writeFile(t, dir, "main.go", "package main\n\nimport \"./local\"\n\nfunc main() {}\n")
	writeFile(t, dir, "local/local.go", "package local\n")

	a := NewRegexDependencyAnalyzer(dir)
	main := filepath.Join(dir, "main.go")

	deps1, err := a.ExtractDependencies(main)
	require.NoError(t, err)
	require.Len(t, deps1, 1)

	// Повторный вызов — из кэша (тот же результат).
	deps2, err := a.ExtractDependencies(main)
	require.NoError(t, err)
	assert.Equal(t, deps1, deps2)

	// Изменение файла (другой размер + mtime) — инвалидация кэша.
	require.NoError(t, os.WriteFile(main,
		[]byte("package main\n\nimport (\n\t\"./local\"\n)\n\nfunc main() {}\n// хвост\n"), 0o644))
	require.NoError(t, os.Chtimes(main, time.Now(), time.Now().Add(time.Hour)))
	deps3, err := a.ExtractDependencies(main)
	require.NoError(t, err)
	assert.Equal(t, deps1, deps3, "зависимость та же, но результат пересчитан")
}

func TestRegexDependencyAnalyzerSelfExcluded(t *testing.T) {
	// Пакет импортирует сам себя через go.mod — сам себе зависимостью не считается.
	dir := t.TempDir()
	writeFile(t, dir, "go.mod", "module example.com/proj\n")
	writeFile(t, dir, "pkg/self.go", "package pkg\n\nimport \"example.com/proj/pkg\"\n\nvar _ = 1\n")

	a := NewRegexDependencyAnalyzer(dir)
	deps, err := a.ExtractDependencies(filepath.Join(dir, "pkg", "self.go"))
	require.NoError(t, err)
	assert.NotContains(t, deps, filepath.Join(dir, "pkg", "self.go"))
}

func TestRegexDependencyAnalyzerHugeFileSkipped(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "huge.go")
	body := "package main\n\nimport \"./local\"\n\n" + strings.Repeat("// filler\n", maxDepFileSize/10)
	require.NoError(t, os.WriteFile(p, []byte(body), 0o644))
	writeFile(t, dir, "local/local.go", "package local\n")

	a := NewRegexDependencyAnalyzer(dir)
	imports, err := a.ExtractImports(p)
	require.NoError(t, err)
	assert.Empty(t, imports, "файл больше maxDepFileSize — не сканируется")
}

// --- expandDependencies (BFS) ------------------------------------------------------

func TestExpandDependencies(t *testing.T) {
	dir := t.TempDir()
	path := func(names ...string) string {
		return filepath.Join(append([]string{dir}, names...)...)
	}
	// Цепочка a → b → c → d; глубина 2 собирает только b и c.
	for _, n := range []string{"a.go", "b.go", "c.go", "d.go"} {
		writeFile(t, dir, n, "package main\n")
	}

	a := &stubDepAnalyzer{deps: map[string][]string{
		path("a.go"): {path("b.go")},
		path("b.go"): {path("c.go")},
		path("c.go"): {path("d.go")},
	}}
	known := map[string]bool{path("a.go"): true}

	got := expandDependencies(a, []string{path("a.go")}, []string{".go"}, known)
	require.Len(t, got, 2, "d.go — зависимость третьего уровня, отсечена глубиной")
	assert.Equal(t, path("b.go"), got[0].path)
	assert.Equal(t, path("c.go"), got[1].path)
	assert.False(t, got[0].relevant)
	assert.Equal(t, []string{path("a.go"), path("b.go")}, a.calls,
		"парсятся исходники, а уже известные файлы не перепарсиваются")
}

func TestExpandDependenciesErrorsIgnored(t *testing.T) {
	dir := t.TempDir()
	a1 := filepath.Join(dir, "a.go")
	a2 := filepath.Join(dir, "b.go")
	writeFile(t, dir, "a.go", "package main\n")
	writeFile(t, dir, "b.go", "package main\n")

	a := &stubDepAnalyzer{
		deps: map[string][]string{a1: {a2}},
		errs: map[string]error{a1: fmt.Errorf("диск сломался")},
	}
	got := expandDependencies(a, []string{a1}, []string{".go"}, nil)
	assert.Empty(t, got, "ошибка анализа — файл пропущен, паники нет")
	assert.Equal(t, []string{a1}, a.calls)
}

func TestExpandDependenciesFiltersByExtension(t *testing.T) {
	dir := t.TempDir()
	goFile := filepath.Join(dir, "b.go")
	pyFile := filepath.Join(dir, "b.py")
	writeFile(t, dir, "b.go", "package main\n")
	writeFile(t, dir, "b.py", "x = 1\n")

	a := &stubDepAnalyzer{deps: map[string][]string{
		filepath.Join(dir, "a.go"): {goFile, pyFile},
	}}
	got := expandDependencies(a, []string{filepath.Join(dir, "a.go")}, []string{".go"}, nil)
	require.Len(t, got, 1)
	assert.Equal(t, goFile, got[0].path, ".py отброшен: не в списке расширений")
}

func TestExpandDependenciesParseLimit(t *testing.T) {
	dir := t.TempDir()
	var seeds []string
	for i := 0; i < maxDependencyParses+10; i++ {
		name := fmt.Sprintf("seed_%03d.go", i)
		writeFile(t, dir, name, "package main\n")
		seeds = append(seeds, filepath.Join(dir, name))
	}
	a := &stubDepAnalyzer{deps: map[string][]string{}} // зависимости пустые

	expandDependencies(a, seeds, []string{".go"}, nil)
	assert.LessOrEqual(t, len(a.calls), maxDependencyParses,
		"число проанализированных файлов ограничено maxDependencyParses")
}

func TestExpandDependenciesNilAnalyzer(t *testing.T) {
	assert.Empty(t, expandDependencies(nil, []string{"x.go"}, []string{".go"}, nil))
	assert.Empty(t, expandDependencies(&stubDepAnalyzer{}, nil, []string{".go"}, nil))
}
