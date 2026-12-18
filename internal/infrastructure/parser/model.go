// Package parser строит легковесную «карту» проекта (ProjectMap):
// пакеты, импорты, объявления типов и сигнатуры функций БЕЗ тел.
//
// Карта используется ContextBuilder для Brownfield-сценариев: LLM
// получает компактное «оглавление» кода за доли процента от размера
// оригинальных файлов и может умно выбирать файлы для полной загрузки.
package parser

import (
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// FunctionSig — сигнатура функции или метода без тела.
type FunctionSig struct {
	Name       string   // имя функции/метода
	Receiver   string   // тип-получатель для методов, например "*User"; пусто — функция
	Params     []string // параметры: ["ctx context.Context", "id string"]
	Returns    []string // возвращаемые значения: ["*User", "error"]
	IsExported bool     // имя начинается с заглавной буквы
}

// Signature — полное имя функции/метода вместе с параметрами:
// «Login(ctx, id)» либо для метода «(*User).Validate(ctx)».
func (f FunctionSig) Signature() string {
	if f.Receiver != "" {
		return fmt.Sprintf("(%s).%s(%s)", f.Receiver, f.Name, strings.Join(f.Params, ", "))
	}
	return fmt.Sprintf("%s(%s)", f.Name, strings.Join(f.Params, ", "))
}

// Call — компактный вызов для LLM: «Login(ctx context.Context) (*User, error)».
func (f FunctionSig) Call() string {
	if len(f.Returns) == 0 {
		return f.Signature()
	}
	return f.Signature() + " (" + strings.Join(f.Returns, ", ") + ")"
}

// TypeDecl — объявление типа.
type TypeDecl struct {
	Name       string
	Kind       string // "struct", "interface", "type"
	IsExported bool
}

// FileSummary — краткое описание одного файла: всё, кроме тел функций.
type FileSummary struct {
	FilePath  string
	Package   string
	Imports   []string
	Functions []FunctionSig
	Types     []TypeDecl
}

// ToLLMPrompt форматирует описание файла в компактный текстовый вид для LLM.
// LLM отлично понимает сокращения, поэтому формат однострочный:
//
//	auth.go | pkg: auth | types: User(struct), Validator(interface) |
//	funcs: Login(ctx context.Context, email string) (*User, error); ...
func (s FileSummary) ToLLMPrompt() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s | pkg: %s", filepath.Base(s.FilePath), s.Package)

	if len(s.Types) > 0 {
		parts := make([]string, 0, len(s.Types))
		for _, t := range s.Types {
			parts = append(parts, t.Name+"("+t.Kind+")")
		}
		fmt.Fprintf(&b, " | types: %s", strings.Join(parts, ", "))
	}

	if len(s.Functions) > 0 {
		parts := make([]string, 0, len(s.Functions))
		for _, f := range s.Functions {
			parts = append(parts, f.Call())
		}
		fmt.Fprintf(&b, " | funcs: %s", strings.Join(parts, "; "))
	}

	return b.String()
}

// ProjectMap — карта проекта: краткие описания всех исходных файлов.
type ProjectMap struct {
	Files       map[string]FileSummary // путь → описание файла
	GeneratedAt time.Time
}

// ToLLMPrompt возвращает всю карту текстом (по одному файлу на строку,
// файлы отсортированы по пути для детерминированности промпта).
func (m *ProjectMap) ToLLMPrompt() string {
	if m == nil || len(m.Files) == 0 {
		return ""
	}
	paths := make([]string, 0, len(m.Files))
	for p := range m.Files {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	var b strings.Builder
	for _, p := range paths {
		b.WriteString("- ")
		b.WriteString(m.Files[p].ToLLMPrompt())
		b.WriteString("\n")
	}
	return b.String()
}

// FindFileBySymbol возвращает отсортированный список путей файлов, в которых
// объявлена функция или тип с указанным именем.
func (m *ProjectMap) FindFileBySymbol(name string) []string {
	if m == nil || name == "" {
		return nil
	}
	var out []string
	for p, f := range m.Files {
		if fileDeclares(f, name) {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

// FilesMentioning возвращает отсортированные пути файлов, в которых объявлен
// хотя бы один символ (функция/тип), упомянутый в тексте целым словом.
// Используется ContextBuilder для умного отбора файлов: «обнови функцию
// ValidateUser» → грузим только файл с ValidateUser. Имена короче 3 символов
// игнорируются (защита от ложных совпадений вроде «a», «id»). identRe
// извлекает ASCII-идентификаторы, поэтому русский текст обрабатывается
// без особенностей.
func (m *ProjectMap) FilesMentioning(text string) []string {
	if m == nil || len(m.Files) == 0 || text == "" {
		return nil
	}
	words := make(map[string]bool)
	for _, id := range identRe.FindAllString(text, -1) {
		words[id] = true
	}

	var out []string
	for p, f := range m.Files {
		if fileMentionsSymbols(f, words) {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

// identRe — идентификаторы в тексте (ASCII-имена Go/Python/JS).
var identRe = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*`)

// fileDeclares — файл объявляет символ с таким именем.
func fileDeclares(f FileSummary, name string) bool {
	for _, fn := range f.Functions {
		if fn.Name == name {
			return true
		}
	}
	for _, t := range f.Types {
		if t.Name == name {
			return true
		}
	}
	return false
}

// fileMentionsSymbols — в тексте упомянут хотя бы один символ файла.
func fileMentionsSymbols(f FileSummary, words map[string]bool) bool {
	for _, fn := range f.Functions {
		if len(fn.Name) >= 3 && words[fn.Name] {
			return true
		}
	}
	for _, t := range f.Types {
		if len(t.Name) >= 3 && words[t.Name] {
			return true
		}
	}
	return false
}
