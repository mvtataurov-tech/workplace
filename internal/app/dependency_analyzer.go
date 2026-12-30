package app

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
)

// DependencyAnalyzer — легковесное извлечение зависимостей из файлов
// исходного кода. Используется ContextBuilder для приоритизации контекста:
// файлы, от которых зависят упомянутые в истории файлы, включаются в
// контекст раньше остальных (алфавитных) файлов.
//
// Реализации должны быть быстрыми (регулярные выражения, а не полный AST)
// и детерминированными: для одного и того же файла возвращают одинаковый
// результат. Ошибки не фатальны — вызывающая сторона игнорирует проблемный
// файл и продолжает сборку (graceful degradation).
type DependencyAnalyzer interface {
	// ExtractDependencies возвращает отсортированный список БЕЗ дублей —
	// реальные файлы проекта (существующие пути на диске), от которых
	// зависит filePath. Импорт-спецификаторы, не разрешающиеся в файлы
	// проекта (стандартная библиотека, внешние пакеты), не включаются.
	// Неизвестный язык или отсутствие зависимостей — nil, nil.
	ExtractDependencies(filePath string) ([]string, error)
}

const (
	// maxDependencyDepth — глубина BFS при разворачивании зависимостей
	// (1 — прямые зависимости упомянутых файлов, 2 — зависимости
	// зависимостей; далее не идём, чтобы не замедлять сборку).
	maxDependencyDepth = 2

	// maxDependencyParses — предел числа проанализированных файлов за одну
	// разворачивание: защита бюджета ~50 мс на сборку контекста в репозиториях
	// с большим числом упоминаний.
	maxDependencyParses = 64

	// maxDepFileSize — файлы больше этого размера не анализируются:
	// у гигантских сгенерированных файлов цена регулярного скана
	// не оправдана.
	maxDepFileSize = 1 << 20 // 1 MiB

	// maxPackageFilesPerImport — предел числа файлов, взятых из каталога
	// пакета при разрешении одного импорта.
	maxPackageFilesPerImport = 5
)

// Регулярные выражения извлечения импортов (компилируются один раз —
// требование скорости: анализ не должен замедлять сборку контекста).
var (
	// goImportSingleRe — import "path" и import alias "path".
	goImportSingleRe = regexp.MustCompile(`(?m)^[ \t]*import[ \t]+(?:[A-Za-z_][\w.]*[ \t]+)?"([^"\n]+)"`)
	// goImportBlockRe — блочная форма import ( ... ).
	goImportBlockRe = regexp.MustCompile(`(?s)\bimport[ \t]*\(([^)]*)\)`)
	goQuotedRe      = regexp.MustCompile(`"([^"\n]*)"`)

	// pyImportRe — import a, b.c (список через запятую).
	pyImportRe = regexp.MustCompile(`(?m)^[ \t]*import[ \t]+([A-Za-z_][\w.]*(?:[ \t]*,[ \t]*[A-Za-z_][\w.]*)*)`)
	// pyFromRe — from a.b import x и from .mod import x (включая точки).
	pyFromRe = regexp.MustCompile(`(?m)^[ \t]*from[ \t]+([.A-Za-z_][\w.]*)[ \t]+import\b`)

	// jsFromRe — import x from "spec", import {a} from "spec",
	// export {a} from "spec" (между ключевым словом и from — что угодно
	// кроме ;, ' и ").
	jsFromRe = regexp.MustCompile(`\b(?:import|export)\b[^;'"]*?\bfrom[ \t]*['"]([^'"\n]+)['"]`)
	// jsBareRe — import "spec" (побочный эффект).
	jsBareRe = regexp.MustCompile(`\bimport[ \t]*['"]([^'"\n]+)['"]`)
	// jsRequireRe — require("spec").
	jsRequireRe = regexp.MustCompile(`\brequire[ \t]*\([ \t]*['"]([^'"\n]+)['"][ \t]*\)`)

	// goModuleRe — путь модуля из go.mod.
	goModuleRe = regexp.MustCompile(`(?m)^module[ \t]+(\S+)`)
)

// jsDependencyExts — расширения, которые перебираются при разрешении
// относительного JS/TS-импорта ("./util" → ./util.js, ./util.ts, …).
var jsDependencyExts = []string{".js", ".jsx", ".ts", ".tsx", ".mjs", ".cjs"}

// depCacheEntry — кэшированные зависимости файла.
type depCacheEntry struct {
	fp   fileFingerprint
	deps []string
}

// RegexDependencyAnalyzer — реализация DependencyAnalyzer на регулярных
// выражениях для Go, Python и JS/TS. Импорт-спецификаторы разрешаются в
// реальные файлы проекта относительно rootDir:
//
//   - Go: относительные импорты ("./util", "../pkg") — от каталога файла;
//     остальной путь сопоставляется с module из go.mod rootDir
//     ("example.com/proj/internal/auth" → <root>/internal/auth); каталог
//     пакета — до maxPackageFilesPerImport .go-файлов;
//   - Python: from .mod / from ..mod — от каталога файла вверх на число
//     точек; абсолютные — из rootDir и каталога файла; суффиксы .py и
//     каталоги с __init__.py;
//   - JS/TS: только относительные спецификаторы (bare — это node_modules);
//     перебор расширений из jsDependencyExts и index-файлов.
//
// Результаты кэшируются по отпечатку файла (mtime + size): повторные
// сборки контекста не платят за парсинг. Потокобезопасен.
type RegexDependencyAnalyzer struct {
	rootDir string

	mu           sync.Mutex
	deps         map[string]depCacheEntry
	module       string // путь модуля из go.mod ("" — не загружен или нет)
	moduleLoaded bool
}

// compile-time проверка реализации интерфейса.
var _ DependencyAnalyzer = (*RegexDependencyAnalyzer)(nil)

// NewRegexDependencyAnalyzer создаёт анализатор зависимостей с корнем
// проекта rootDir (для разрешения импорт-спецификаторов в файлы).
func NewRegexDependencyAnalyzer(rootDir string) *RegexDependencyAnalyzer {
	return &RegexDependencyAnalyzer{rootDir: rootDir, deps: make(map[string]depCacheEntry)}
}

// ExtractDependencies возвращает файлы проекта, от которых зависит filePath
// (см. интерфейс DependencyAnalyzer). Результат кэшируется по отпечатку
// файла и инвалидируется при его изменении.
func (a *RegexDependencyAnalyzer) ExtractDependencies(filePath string) ([]string, error) {
	filePath = filepath.Clean(filePath)
	info, err := os.Stat(filePath)
	if err != nil {
		return nil, fmt.Errorf("dependency analyzer: stat %q: %w", filePath, err)
	}
	fp := fileFingerprint{modTime: info.ModTime(), size: info.Size()}

	a.mu.Lock()
	if e, ok := a.deps[filePath]; ok && e.fp == fp {
		a.mu.Unlock()
		return e.deps, nil
	}
	a.mu.Unlock()

	imports, err := a.ExtractImports(filePath)
	if err != nil {
		return nil, err
	}

	fileDir := filepath.Dir(filePath)
	seen := make(map[string]bool, len(imports))
	var resolved []string
	for _, spec := range imports {
		for _, dep := range a.resolve(fileDir, filePath, spec) {
			dep = filepath.Clean(dep)
			if dep == filePath || seen[dep] {
				continue
			}
			seen[dep] = true
			resolved = append(resolved, dep)
		}
	}
	sort.Strings(resolved)

	a.mu.Lock()
	a.deps[filePath] = depCacheEntry{fp: fp, deps: resolved}
	a.mu.Unlock()
	return resolved, nil
}

// ExtractImports возвращает «сырые» импорт-спецификаторы файла: язык
// определяется расширением. Экспортируется для тестов и диагностики;
// ExtractDependencies использует тот же метод перед разрешением путей.
func (a *RegexDependencyAnalyzer) ExtractImports(filePath string) ([]string, error) {
	info, err := os.Stat(filePath)
	if err != nil {
		return nil, fmt.Errorf("dependency analyzer: stat %q: %w", filePath, err)
	}
	if info.Size() > maxDepFileSize {
		return nil, nil // гигантский файл — скан не оправдан
	}
	data, err := os.ReadFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("dependency analyzer: чтение %q: %w", filePath, err)
	}
	return extractImports(depLanguage(filePath), string(data)), nil
}

// depLanguage — язык файла по расширению ("" — неизвестен).
func depLanguage(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".go":
		return "go"
	case ".py":
		return "py"
	case ".js", ".jsx", ".ts", ".tsx", ".mjs", ".cjs":
		return "js"
	}
	return ""
}

// extractImports извлекает импорт-спецификаторы из исходного текста
// по языку. Неизвестный язык — пусто.
func extractImports(lang, src string) []string {
	var raw []string
	switch lang {
	case "go":
		raw = append(raw, regexpSubmatches(goImportSingleRe, src)...)
		for _, block := range goImportBlockRe.FindAllStringSubmatch(src, -1) {
			raw = append(raw, regexpSubmatches(goQuotedRe, block[1])...)
		}
	case "py":
		for _, list := range regexpSubmatches(pyImportRe, src) {
			for _, name := range strings.Split(list, ",") {
				if name = strings.TrimSpace(name); name != "" {
					raw = append(raw, name)
				}
			}
		}
		raw = append(raw, regexpSubmatches(pyFromRe, src)...)
	case "js":
		raw = append(raw, regexpSubmatches(jsFromRe, src)...)
		raw = append(raw, regexpSubmatches(jsBareRe, src)...)
		raw = append(raw, regexpSubmatches(jsRequireRe, src)...)
	}
	return raw
}

// regexpSubmatches — все захватывающие группы $1 совпадений выражения.
func regexpSubmatches(re *regexp.Regexp, src string) []string {
	ms := re.FindAllStringSubmatch(src, -1)
	out := make([]string, 0, len(ms))
	for _, m := range ms {
		out = append(out, m[1])
	}
	return out
}

// resolve разрешает один импорт-спецификатор в файлы проекта; язык
// определяется расширением файла-источника filePath.
func (a *RegexDependencyAnalyzer) resolve(fileDir, filePath, spec string) []string {
	switch depLanguage(filePath) {
	case "go":
		return a.resolveGo(fileDir, spec)
	case "py":
		return a.resolvePy(fileDir, spec)
	case "js":
		return a.resolveJS(fileDir, spec)
	}
	return nil
}

// resolveGo — разрешение Go-импорта: относительный путь (от каталога
// импортирующего файла) или путь модуля из go.mod.
func (a *RegexDependencyAnalyzer) resolveGo(fileDir, spec string) []string {
	var base string
	switch {
	case spec == "." || spec == ".." || strings.HasPrefix(spec, "./") || strings.HasPrefix(spec, "../"):
		base = filepath.Clean(filepath.Join(fileDir, filepath.FromSlash(spec)))
	default:
		mod := a.modulePath()
		if mod == "" {
			return nil // go.mod не найден — разрешить нечем
		}
		switch {
		case spec == mod:
			base = a.rootDir
		case strings.HasPrefix(spec, mod+"/"):
			base = filepath.Join(a.rootDir, filepath.FromSlash(strings.TrimPrefix(spec, mod+"/")))
		default:
			return nil // стандартная библиотека или внешний пакет
		}
	}
	return goFilesAt(base)
}

// goFilesAt — файлы по базовому пути импорта: одиночный файл base.go
// либо каталог пакета (до maxPackageFilesPerImport .go-файлов).
func goFilesAt(base string) []string {
	if fi, err := os.Stat(base); err == nil && !fi.IsDir() {
		return []string{base}
	}
	if files, err := filepath.Glob(base + ".go"); err == nil && len(files) > 0 {
		return files
	}
	files, err := filepath.Glob(filepath.Join(base, "*.go"))
	if err != nil {
		return nil
	}
	sort.Strings(files)
	if len(files) > maxPackageFilesPerImport {
		files = files[:maxPackageFilesPerImport]
	}
	return files
}

// modulePath — путь модуля из go.mod rootDir (читается лениво, один раз).
func (a *RegexDependencyAnalyzer) modulePath() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.moduleLoaded {
		return a.module
	}
	a.moduleLoaded = true
	data, err := os.ReadFile(filepath.Join(a.rootDir, "go.mod"))
	if err == nil {
		if m := goModuleRe.FindStringSubmatch(string(data)); m != nil {
			a.module = m[1]
		}
	}
	return a.module
}

// resolvePy — разрешение Python-импорта: `from .mod import x` /
// `from pkg.mod import x`. Точки — уровни вверх от каталога файла;
// абсолютные пути ищутся в rootDir и в каталоге файла.
func (a *RegexDependencyAnalyzer) resolvePy(fileDir, spec string) []string {
	dots := 0
	for dots < len(spec) && spec[dots] == '.' {
		dots++
	}
	var parts []string
	if name := strings.Trim(spec[dots:], "."); name != "" {
		parts = strings.Split(name, ".")
	}

	// Каталог поиска: относительный импорт — от каталога файла вверх на
	// (dots-1) уровней; абсолютный — rootDir и каталог файла.
	var searchDirs []string
	if dots > 0 {
		base := fileDir
		for i := 1; i < dots; i++ {
			base = filepath.Dir(base)
		}
		searchDirs = []string{base}
	} else {
		searchDirs = []string{a.rootDir, fileDir}
	}

	var out []string
	for _, d := range searchDirs {
		dir := filepath.Join(append([]string{d}, parts...)...)
		if p := dir + ".py"; depFileExists(p) {
			out = append(out, p)
		}
		if p := filepath.Join(dir, "__init__.py"); depFileExists(p) {
			out = append(out, p)
		}
	}
	return out
}

// resolveJS — разрешение JS/TS-импорта: только относительные спецификаторы
// (bare — пакеты node_modules, вне проекта). Перебор: путь как есть, путь
// с каждым расширением, index-файл каталога.
func (a *RegexDependencyAnalyzer) resolveJS(fileDir, spec string) []string {
	if !(spec == "." || spec == ".." || strings.HasPrefix(spec, "./") || strings.HasPrefix(spec, "../")) {
		return nil
	}
	base := filepath.Clean(filepath.Join(fileDir, filepath.FromSlash(spec)))
	var out []string
	seen := make(map[string]bool, len(jsDependencyExts)*2+1)
	add := func(p string) {
		if !seen[p] && depFileExists(p) {
			seen[p] = true
			out = append(out, p)
		}
	}
	add(base) // спецификатор уже может содержать расширение
	for _, ext := range jsDependencyExts {
		add(base + ext)
	}
	for _, ext := range jsDependencyExts {
		add(filepath.Join(base, "index"+ext))
	}
	return out
}

// depFileExists — существует ли путь и является ли файлом.
func depFileExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && !fi.IsDir()
}

// expandDependencies — Шаг Б ранжирования файлов в контексте: BFS от
// seeds (файлы, явно упомянутые в истории) глубиной до maxDependencyDepth,
// собирающий файлы проекта, от которых они зависят. Файлы, уже ранжированные
// (known — упомянутые), и файлы с чужими расширениями пропускаются;
// зависимый файл, присутствующий в общем списке, _промоутится_ на позицию
// сразу за упоминаниями. Порядок — по уровням BFS, детерминированный
// (зависимости внутри одного файла отсортированы анализатором).
//
// Ошибки анализа игнорируются (graceful degradation): проблемный файл
// пропускается, обход продолжается. Общее число проанализированных файлов
// ограничено maxDependencyParses — защита бюджета ~50 мс на сборку.
func expandDependencies(a DependencyAnalyzer, seeds []string, exts []string, known map[string]bool) []rankedFile {
	if a == nil || len(seeds) == 0 {
		return nil
	}
	extOK := make(map[string]bool, len(exts))
	for _, e := range exts {
		extOK[strings.ToLower(e)] = true
	}

	visited := make(map[string]bool, len(known)+len(seeds))
	for p := range known {
		visited[filepath.Clean(p)] = true
	}

	var out []rankedFile
	frontier := append([]string(nil), seeds...)
	parses := 0
	for depth := 0; depth < maxDependencyDepth && len(frontier) > 0 && parses < maxDependencyParses; depth++ {
		var next []string
		for _, f := range frontier {
			if parses >= maxDependencyParses {
				break
			}
			parses++
			deps, err := a.ExtractDependencies(f)
			if err != nil {
				continue // файл нечитаем — пропускаем, обход продолжается
			}
			for _, d := range deps {
				d = filepath.Clean(d)
				if visited[d] || !extOK[strings.ToLower(filepath.Ext(d))] || !depFileExists(d) {
					continue
				}
				visited[d] = true
				out = append(out, rankedFile{path: d})
				next = append(next, d)
			}
		}
		frontier = next
	}
	return out
}
