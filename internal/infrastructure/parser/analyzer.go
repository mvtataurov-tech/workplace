package parser

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// CodeAnalyzer — построение карты проекта по исходному коду.
// Реализации: GoAnalyzer (полный AST через go/ast) и RegexAnalyzer
// (лёгкие regex-парсеры Python/JS на будущее).
type CodeAnalyzer interface {
	// AnalyzeDir сканирует директорию рекурсивно и возвращает карту проекта.
	AnalyzeDir(dir string, extensions []string) (*ProjectMap, error)
	// GetFileSummary возвращает краткое описание конкретного файла.
	GetFileSummary(filePath string) (*FileSummary, error)
}

// --- Общие помощники ----------------------------------------------------------

// NormalizeExts нормализует список расширений: "go"/".GO" → ".go";
// пустой список → [".go"] (основной язык проекта).
func NormalizeExts(exts []string) []string {
	out := make([]string, 0, len(exts))
	for _, e := range exts {
		e = strings.TrimSpace(strings.ToLower(e))
		if e == "" {
			continue
		}
		if !strings.HasPrefix(e, ".") {
			e = "." + e
		}
		out = append(out, e)
	}
	if len(out) == 0 {
		return []string{".go"}
	}
	return out
}

// skipDirs — «мусорные» каталоги, которые не сканируются при обходе:
// зависимости, артефакты сборки и кэши. Рекурсивный спуск в node_modules
// или vendor убивает производительность анализа на реальных проектах.
var skipDirs = map[string]struct{}{
	"node_modules": {},
	"vendor":       {},
	".git":         {},
	"dist":         {},
	"build":        {},
	"__pycache__":  {},
}

// skipDir решает, пропускать ли каталог при обходе. Помимо явного списка,
// пропускаются все скрытые каталоги (.git, .workplace и т.п.).
func skipDir(name string) bool {
	if _, ok := skipDirs[name]; ok {
		return true
	}
	return strings.HasPrefix(name, ".") && name != "."
}

// WalkSourceFiles обходит директорию dir и вызывает fn для каждого файла
// с разрешённым расширением. Служебные каталоги (скрытые, vendor,
// node_modules, dist/build/__pycache__) пропускаются через filepath.SkipDir —
// рекурсия в них не спускается вовсе. Используется и анализатором, и
// сервисом кэширования — логика обхода единая.
func WalkSourceFiles(dir string, extensions []string, fn func(path string) error) error {
	exts := NormalizeExts(extensions)
	return filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if skipDir(d.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		ext := strings.ToLower(filepath.Ext(path))
		for _, e := range exts {
			if ext == e {
				return fn(path)
			}
		}
		return nil
	})
}

// --- GoAnalyzer -----------------------------------------------------------------

// GoAnalyzer — CodeAnalyzer для Go на стандартном пакете go/ast.
// Извлекаются только объявления: пакет, импорты, type-спецификации и
// сигнатуры функций. Тела функций не сериализуются (и обнуляются сразу
// после извлечения сигнатуры) — экономия памяти и времени.
type GoAnalyzer struct {
	warn func(format string, args ...any) // лог-предупреждение о битых файлах
}

var _ CodeAnalyzer = (*GoAnalyzer)(nil)

// NewGoAnalyzer создаёт AST-анализатор Go. Необязательный аргумент —
// функция логирования предупреждений (битые файлы); по умолчанию log.Printf.
func NewGoAnalyzer(warn ...func(format string, args ...any)) *GoAnalyzer {
	g := &GoAnalyzer{}
	if len(warn) > 0 && warn[0] != nil {
		g.warn = warn[0]
	} else {
		g.warn = log.Printf
	}
	return g
}

// AnalyzeDir сканирует директорию и строит карту проекта.
// Файлы с синтаксическими ошибками пропускаются с предупреждением в лог —
// анализ не должен падать из-за одного битого файла (устойчивость к
// полусостоянию рабочего дерева Brownfield-проекта).
func (g *GoAnalyzer) AnalyzeDir(dir string, extensions []string) (*ProjectMap, error) {
	pmap := &ProjectMap{
		Files:       make(map[string]FileSummary),
		GeneratedAt: time.Now(),
	}

	err := WalkSourceFiles(dir, extensions, func(path string) error {
		sum, err := g.analyzeGoFile(path)
		if err != nil {
			g.warn("parser: анализ файла %q пропущен: %v", path, err)
			return nil // битый файл — предупреждение, а не ошибка обхода
		}
		pmap.Files[path] = *sum
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("parser: обход директории %q: %w", dir, err)
	}
	return pmap, nil
}

// GetFileSummary возвращает краткое описание одного Go-файла.
func (g *GoAnalyzer) GetFileSummary(filePath string) (*FileSummary, error) {
	sum, err := g.analyzeGoFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("parser: файл %q: %w", filePath, err)
	}
	return sum, nil
}

// analyzeGoFile парсит один файл и извлекает «оглавление» без тел функций.
func (g *GoAnalyzer) analyzeGoFile(path string) (*FileSummary, error) {
	fset := token.NewFileSet()
	// SkipObjectResolution: разрешение объектов не нужно — читаем только
	// объявления, что заметно ускоряет парсинг больших файлов.
	f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}

	sum := &FileSummary{
		FilePath: filepath.Clean(path),
		Package:  f.Name.Name,
	}
	for _, imp := range f.Imports {
		if imp.Path.Value != "" {
			sum.Imports = append(sum.Imports, strings.Trim(imp.Path.Value, `"`))
		}
	}

	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			// Тело функции больше не нужно — обнуляем до сериализации,
			// чтобы не держать его в памяти (требование экономии).
			d.Body = nil
			sum.Functions = append(sum.Functions, funcSig(d))
		case *ast.GenDecl:
			if d.Tok != token.TYPE {
				continue // var/const/import-спецификации нас не интересуют
			}
			for _, spec := range d.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok {
					continue
				}
				sum.Types = append(sum.Types, TypeDecl{
					Name:       ts.Name.Name,
					Kind:       typeKind(ts.Type),
					IsExported: ast.IsExported(ts.Name.Name),
				})
			}
		}
	}
	return sum, nil
}

// funcSig извлекает сигнатуру функции или метода. Для методов (recv != nil)
// получатель записывается в Receiver: «(*User).Validate».
func funcSig(fn *ast.FuncDecl) FunctionSig {
	sig := FunctionSig{
		Name:       fn.Name.Name,
		IsExported: ast.IsExported(fn.Name.Name),
	}
	if fn.Recv != nil && len(fn.Recv.List) > 0 {
		// exprString вернёт тип без имени параметра: «*User», «User».
		sig.Receiver = exprString(fn.Recv.List[0].Type)
	}
	sig.Params = fieldStrings(fn.Type.Params)
	sig.Returns = fieldStrings(fn.Type.Results)
	return sig
}

// typeKind определяет род объявления типа.
func typeKind(e ast.Expr) string {
	switch e.(type) {
	case *ast.StructType:
		return "struct"
	case *ast.InterfaceType:
		return "interface"
	default:
		return "type"
	}
}

// fieldStrings форматирует список полей в ["ctx context.Context", "id string"]:
// имена группируются с общим типом («email, password string»).
func fieldStrings(fl *ast.FieldList) []string {
	if fl == nil {
		return nil
	}
	var out []string
	for _, f := range fl.List {
		typ := exprString(f.Type)
		if len(f.Names) > 0 {
			names := make([]string, len(f.Names))
			for i, n := range f.Names {
				names[i] = n.Name
			}
			out = append(out, strings.Join(names, ", ")+" "+typ)
		} else {
			out = append(out, typ)
		}
	}
	return out
}

// exprString — строковое представление выражения типа через go/printer
// (стандартная библиотека, внешних зависимостей не требует).
func exprString(n ast.Expr) string {
	var buf strings.Builder
	if err := printer.Fprint(&buf, token.NewFileSet(), n); err != nil {
		return ""
	}
	return buf.String()
}

// --- RegexAnalyzer (Python / JS-заготовки) ---------------------------------------

// RegexAnalyzer — лёгкий анализатор на регулярных выражениях для языков,
// где полноценный AST-парсер недоступен из стандартной библиотеки Go.
// Даёт грубое «оглавление» файла (импорты, функции, классы) — достаточно
// для карты проекта. Заменяется на настоящий парсер по мере надобности.
type RegexAnalyzer struct {
	lang    string // "python" | "javascript"
	ext     string // расширение по умолчанию
	imports []*regexp.Regexp
	funcs   []*regexp.Regexp
	classes *regexp.Regexp
	warn    func(format string, args ...any)
}

var _ CodeAnalyzer = (*RegexAnalyzer)(nil)

// NewPythonAnalyzer создаёт regex-анализатор Python.
func NewPythonAnalyzer(warn ...func(format string, args ...any)) *RegexAnalyzer {
	r := &RegexAnalyzer{lang: "python", ext: ".py"}
	// import os / from pkg.mod import ...
	r.imports = append(r.imports, regexp.MustCompile(`(?m)^[ \t]*(?:import|from)[ \t]+([A-Za-z_][\w.]*)`))
	// def name(...) / async def name(...)
	r.funcs = append(r.funcs, regexp.MustCompile(`(?m)^([ \t]*)(?:async[ \t]+)?def[ \t]+(\w+)[ \t]*\(([^)]*)\)`))
	// class Name
	r.classes = regexp.MustCompile(`(?m)^class[ \t]+(\w+)`)
	r.setWarn(warn)
	return r
}

// NewJSAnalyzer создаёт regex-анализатор JavaScript/TypeScript.
func NewJSAnalyzer(warn ...func(format string, args ...any)) *RegexAnalyzer {
	r := &RegexAnalyzer{lang: "javascript", ext: ".js"}
	// import ... from 'pkg' / require('pkg')
	r.imports = append(r.imports,
		regexp.MustCompile(`(?m)^[ \t]*import[^\n]*?['"]([^'"]+)['"]`),
		regexp.MustCompile(`require\(['"]([^'"]+)['"]\)`),
	)
	// function name(...) / export default async function
	r.funcs = append(r.funcs,
		regexp.MustCompile(`(?m)^[ \t]*(?:export[ \t]+)?(?:default[ \t]+)?(?:async[ \t]+)?function[ \t]+(\w+)[ \t]*\(([^)]*)\)`),
		// const name = (...) => ...
		regexp.MustCompile(`(?m)^[ \t]*(?:export[ \t]+)?(?:default[ \t]+)?const[ \t]+(\w+)[ \t]*=[ \t]*(?:async[ \t]*)?\(([^)]*)\)[ \t]*=>`),
	)
	r.classes = regexp.MustCompile(`(?m)^[ \t]*(?:export[ \t]+)?(?:default[ \t]+)?class[ \t]+(\w+)`)
	r.setWarn(warn)
	return r
}

func (r *RegexAnalyzer) setWarn(warn []func(format string, args ...any)) {
	if len(warn) > 0 && warn[0] != nil {
		r.warn = warn[0]
	} else {
		r.warn = log.Printf
	}
}

// AnalyzeDir сканирует директорию (расширения по умолчанию — .py/.js).
func (r *RegexAnalyzer) AnalyzeDir(dir string, extensions []string) (*ProjectMap, error) {
	if len(extensions) == 0 {
		extensions = []string{r.ext}
	}
	pmap := &ProjectMap{
		Files:       make(map[string]FileSummary),
		GeneratedAt: time.Now(),
	}
	err := WalkSourceFiles(dir, extensions, func(path string) error {
		sum, err := r.GetFileSummary(path)
		if err != nil {
			r.warn("parser(%s): анализ файла %q пропущен: %v", r.lang, path, err)
			return nil
		}
		pmap.Files[path] = *sum
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("parser(%s): обход директории %q: %w", r.lang, dir, err)
	}
	return pmap, nil
}

// GetFileSummary извлекает «оглавление» одного файла регулярными выражениями.
func (r *RegexAnalyzer) GetFileSummary(filePath string) (*FileSummary, error) {
	data, err := os.ReadFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("parser(%s): чтение %q: %w", r.lang, filePath, err)
	}

	name := filepath.Base(filePath)
	sum := &FileSummary{
		FilePath: filepath.Clean(filePath),
		// «Пакет» для скриптовых языков — имя модуля (имя файла без расширения).
		Package: strings.TrimSuffix(name, filepath.Ext(name)),
	}

	for _, re := range r.imports {
		for _, m := range re.FindAllStringSubmatch(string(data), -1) {
			sum.Imports = append(sum.Imports, m[1])
		}
	}
	for _, re := range r.funcs {
		for _, m := range re.FindAllStringSubmatch(string(data), -1) {
			// У Python funcs-regex имеет 3 группы (отступ, имя, параметры).
			paramGroup := m[len(m)-1]
			fname := m[len(m)-2]
			sum.Functions = append(sum.Functions, FunctionSig{
				Name:       fname,
				Params:     splitParams(paramGroup),
				IsExported: isExportedName(fname),
			})
		}
	}
	for _, m := range r.classes.FindAllStringSubmatch(string(data), -1) {
		sum.Types = append(sum.Types, TypeDecl{
			Name:       m[1],
			Kind:       "type", // класс — род «type» до уточнения
			IsExported: isExportedName(m[1]),
		})
	}
	return sum, nil
}

// splitParams разбирает список параметров «a, b type» в срез строк,
// отбрасывая пустые элементы и self (Python-конвенция).
func splitParams(raw string) []string {
	var out []string
	for _, p := range strings.Split(raw, ",") {
		p = strings.TrimSpace(p)
		if p == "" || p == "self" {
			continue
		}
		out = append(out, p)
	}
	return out
}

// isExportedName — эвристика экспорта: первая буква заглавная.
func isExportedName(name string) bool {
	if name == "" {
		return false
	}
	r0 := rune(name[0])
	return r0 >= 'A' && r0 <= 'Z'
}

// --- Фабрика ---------------------------------------------------------------------

// New возвращает анализатор для языка: "go" (по умолчанию),
// "python"/"py", "javascript"/"js"/"typescript"/"ts".
func New(lang string, warn ...func(format string, args ...any)) CodeAnalyzer {
	switch strings.ToLower(strings.TrimPrefix(strings.TrimSpace(lang), ".")) {
	case "py", "python":
		return NewPythonAnalyzer(warn...)
	case "js", "javascript", "ts", "typescript":
		return NewJSAnalyzer(warn...)
	default:
		return NewGoAnalyzer(warn...)
	}
}
