package parser

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sampleDir — каталог с фикстурой реального Go-кода.
const sampleDir = "testdata/sample_go_project"

// findFunc ищет функцию по имени в описании файла.
func findFunc(funcs []FunctionSig, name string) *FunctionSig {
	for i := range funcs {
		if funcs[i].Name == name {
			return &funcs[i]
		}
	}
	return nil
}

// findType ищет тип по имени в описании файла.
func findType(types []TypeDecl, name string) *TypeDecl {
	for i := range types {
		if types[i].Name == name {
			return &types[i]
		}
	}
	return nil
}

// analyzeSample парсит фикстуру и возвращает описание auth.go.
func analyzeSample(t *testing.T) (*ProjectMap, FileSummary) {
	t.Helper()
	g := NewGoAnalyzer()
	pmap, err := g.AnalyzeDir(sampleDir, nil)
	require.NoError(t, err)

	var sum FileSummary
	found := false
	for _, f := range pmap.Files {
		if strings.HasSuffix(f.FilePath, "auth.go") {
			sum = f
			found = true
		}
	}
	require.True(t, found, "auth.go найден в карте проекта")
	return pmap, sum
}

// --- Базовый анализ фикстуры ------------------------------------------------------

func TestAnalyzeDirSampleProject(t *testing.T) {
	_, sum := analyzeSample(t)

	// Пакет и импорты.
	assert.Equal(t, "auth", sum.Package)
	assert.Contains(t, sum.Imports, "context")
	assert.Contains(t, sum.Imports, "errors")

	// Типы: структура и интерфейс.
	user := findType(sum.Types, "User")
	require.NotNil(t, user)
	assert.Equal(t, "struct", user.Kind)
	assert.True(t, user.IsExported)

	validator := findType(sum.Types, "Validator")
	require.NotNil(t, validator)
	assert.Equal(t, "interface", validator.Kind)

	// Функция Login: имя, параметры (сгруппированные имена), возвраты.
	login := findFunc(sum.Functions, "Login")
	require.NotNil(t, login)
	assert.Equal(t, []string{"ctx context.Context", "email, password string"}, login.Params)
	assert.Equal(t, []string{"*User", "error"}, login.Returns)
	assert.True(t, login.IsExported)
	assert.Empty(t, login.Receiver, "у функции нет получателя")

	// Метод Validate: получатель отражён в сигнатуре.
	validate := findFunc(sum.Functions, "Validate")
	require.NotNil(t, validate)
	assert.Equal(t, "*User", validate.Receiver)
	assert.True(t, validate.IsExported)
	assert.Equal(t, []string{"bool"}, validate.Returns)

	// Неэкспортированная функция.
	hash := findFunc(sum.Functions, "hashPassword")
	require.NotNil(t, hash)
	assert.False(t, hash.IsExported)
	assert.Equal(t, []string{"pwd string"}, hash.Params)
}

func TestFunctionBodiesNotIncluded(t *testing.T) {
	_, sum := analyzeSample(t)
	prompt := sum.ToLLMPrompt()

	// Строки, встречающиеся только в телах/var-объявлениях (не в сигнатурах),
	// не должны попасть в карту — тела функций игнорируются.
	assert.NotContains(t, prompt, "bad credentials", "тело/var не попадают в карту")
	assert.NotContains(t, prompt, "-hashed", "тело функции hashPassword не попало")
	assert.NotContains(t, prompt, "ErrBadCredentials")
}

func TestFileSummaryToLLMPromptReadable(t *testing.T) {
	_, sum := analyzeSample(t)
	prompt := sum.ToLLMPrompt()

	// Компактный однострочный формат, понятный LLM.
	assert.Contains(t, prompt, "auth.go | pkg: auth")
	assert.Contains(t, prompt, "User(struct)")
	assert.Contains(t, prompt, "Validator(interface)")
	assert.Contains(t, prompt, "Login(ctx context.Context, email, password string) (*User, error)")
	assert.Contains(t, prompt, "(*User).Validate(", "метод отражает получателя")

	// Одна строка — никаких тел и переносов.
	assert.Equal(t, 0, strings.Count(prompt, "\n"))
}

func TestProjectMapToLLMPromptSorted(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"b.go", "a.go"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, n), []byte("package main\n\nfunc Zed() {}\n"), 0o644))
	}

	g := NewGoAnalyzer()
	pmap, err := g.AnalyzeDir(dir, nil)
	require.NoError(t, err)

	prompt := pmap.ToLLMPrompt()
	lines := strings.Split(strings.TrimSpace(prompt), "\n")
	require.Len(t, lines, 2)
	assert.Contains(t, lines[0], "a.go", "файлы отсортированы по пути (детерминизм)")
	assert.Contains(t, lines[1], "b.go")
	assert.True(t, strings.HasPrefix(lines[0], "- "))

	// Пустая карта — пустая строка.
	assert.Equal(t, "", (&ProjectMap{}).ToLLMPrompt())
}

// --- Устойчивость к битым файлам ---------------------------------------------------

func TestBrokenFileSkippedWithWarning(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "good.go"), []byte("package main\n\n// Ok делает дело.\nfunc Ok() {}\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "broken.go"), []byte("package main\n\nfunc broken( { \n"), 0o644))

	var warnings []string
	g := NewGoAnalyzer(func(format string, args ...any) {
		warnings = append(warnings, fmt.Sprintf(format, args...))
	})

	pmap, err := g.AnalyzeDir(dir, nil)
	require.NoError(t, err, "битый файл не роняет анализ")
	assert.Len(t, pmap.Files, 1)

	for _, f := range pmap.Files {
		assert.True(t, strings.HasSuffix(f.FilePath, "good.go"))
	}
	require.NotEmpty(t, warnings, "о битом файле записано предупреждение")
	assert.Contains(t, warnings[0], "broken.go")
}

func TestGetFileSummarySingleFile(t *testing.T) {
	g := NewGoAnalyzer()
	sum, err := g.GetFileSummary(filepath.Join(sampleDir, "auth.go"))
	require.NoError(t, err)
	assert.Equal(t, "auth", sum.Package)
	assert.Len(t, sum.Types, 2)
	assert.Len(t, sum.Functions, 3)

	// Битый путь — ошибка.
	_, err = g.GetFileSummary(filepath.Join(sampleDir, "missing.go"))
	require.Error(t, err)
}

func TestAnalyzeDirMissingDirectory(t *testing.T) {
	g := NewGoAnalyzer()
	_, err := g.AnalyzeDir("testdata/no_such_dir", nil)
	require.Error(t, err)
}

// --- Поиск символов -----------------------------------------------------------------

func TestFindFileBySymbolAndFilesMentioning(t *testing.T) {
	pmap, sum := analyzeSample(t)

	got := pmap.FindFileBySymbol("Login")
	require.Len(t, got, 1)
	assert.Equal(t, sum.FilePath, got[0])

	// Тип тоже находится.
	assert.NotEmpty(t, pmap.FindFileBySymbol("Validator"))
	assert.Empty(t, pmap.FindFileBySymbol("NoSuchSymbol"))

	// Упоминание символов в тексте истории (кириллица + идентификаторы).
	got = pmap.FilesMentioning("Обнови функцию Validate и тип User")
	require.Len(t, got, 1)
	assert.Equal(t, sum.FilePath, got[0])

	// Нет упоминаний — пусто; пустой текст — пусто.
	assert.Empty(t, pmap.FilesMentioning("просто текст без символов"))
	assert.Empty(t, pmap.FilesMentioning(""))

	// Короткие имена (< 3 символов) игнорируются.
	m := &ProjectMap{Files: map[string]FileSummary{
		"x.go": {FilePath: "x.go", Functions: []FunctionSig{{Name: "id"}}},
	}}
	assert.Empty(t, m.FilesMentioning("используй id везде"))
}

// --- Regex-анализаторы (Python/JS) ---------------------------------------------------

func TestPythonAnalyzer(t *testing.T) {
	dir := t.TempDir()
	src := "import os\nfrom auth import Login\n\nclass User:\n    def __init__(self, name):\n        self.name = name\n\ndef login(email, password):\n    return True\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "sample.py"), []byte(src), 0o644))

	a := NewPythonAnalyzer()
	sum, err := a.GetFileSummary(filepath.Join(dir, "sample.py"))
	require.NoError(t, err)

	assert.Equal(t, "sample", sum.Package, "модуль = имя файла без расширения")
	assert.Contains(t, sum.Imports, "os")
	assert.Contains(t, sum.Imports, "auth")

	init := findFunc(sum.Functions, "__init__")
	require.NotNil(t, init)
	assert.Equal(t, []string{"name"}, init.Params, "self отброшен")

	loginFn := findFunc(sum.Functions, "login")
	require.NotNil(t, loginFn)
	assert.Equal(t, []string{"email", "password"}, loginFn.Params)

	user := findType(sum.Types, "User")
	require.NotNil(t, user)
	assert.True(t, user.IsExported)
}

func TestJSAnalyzer(t *testing.T) {
	dir := t.TempDir()
	src := "import fs from 'fs';\nimport { helper } from './util';\nconst p = require('path');\n\nexport class Session {\n  constructor(opts) {}\n}\n\nexport function createSession(id, ttl) {\n  return new Session();\n}\n\nconst closeSession = (id) => {};\n"
	path := filepath.Join(dir, "session.js")
	require.NoError(t, os.WriteFile(path, []byte(src), 0o644))

	a := NewJSAnalyzer()
	sum, err := a.GetFileSummary(path)
	require.NoError(t, err)

	assert.Equal(t, "session", sum.Package)
	assert.Contains(t, sum.Imports, "fs")
	assert.Contains(t, sum.Imports, "./util")
	assert.Contains(t, sum.Imports, "path")

	require.NotNil(t, findFunc(sum.Functions, "createSession"))
	require.NotNil(t, findFunc(sum.Functions, "closeSession"), "стрелочные функции находятся")
	require.NotNil(t, findType(sum.Types, "Session"))
}

func TestRegexAnalyzerAnalyzeDirAndFactory(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "m.py"), []byte("def go():\n    pass\n"), 0o644))

	// Расширение по умолчанию — .py.
	pmap, err := NewPythonAnalyzer().AnalyzeDir(dir, nil)
	require.NoError(t, err)
	assert.Len(t, pmap.Files, 1)

	// Фабрика языков.
	assert.IsType(t, &GoAnalyzer{}, New("go"))
	assert.IsType(t, &GoAnalyzer{}, New(""))
	assert.IsType(t, &RegexAnalyzer{}, New("python"))
	assert.IsType(t, &RegexAnalyzer{}, New(".ts"))
}

func TestNormalizeExts(t *testing.T) {
	assert.Equal(t, []string{".go"}, NormalizeExts(nil))
	assert.Equal(t, []string{".py", ".js"}, NormalizeExts([]string{"PY", ".js", "  "}))
}
