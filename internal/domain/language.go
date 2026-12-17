package domain

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Language — язык программирования проекта, на котором генерируется код.
type Language string

// Поддерживаемые языки (MVP). JavaScript и TypeScript — отдельные
// значения: у них общий инструментарий, но разные расширения и промпты.
const (
	Go         Language = "go"
	Python     Language = "python"
	JavaScript Language = "javascript"
	TypeScript Language = "typescript"
	Java       Language = "java"
	Rust       Language = "rust"
)

// DefaultLanguage — язык, который используется, если ни конфигурация,
// ни файлы проекта его не определили (так работал генератор до Day 19).
const DefaultLanguage = Go

// LanguageInfo — справочные данные о языке.
type LanguageInfo struct {
	Name          string   // человекочитаемое название
	Extensions    []string // расширения файлов; первое — основное
	FenceTags     []string // допустимые теги fenced-блока (```python)
	CommentStart  string   // префикс однострочного комментария («//» или «#»)
	TestFramework string   // тестовый фреймворк по умолчанию
}

var languageInfo = map[Language]LanguageInfo{
	Go:         {"Go", []string{".go"}, []string{"go", "golang"}, "//", "testing"},
	Python:     {"Python", []string{".py"}, []string{"python", "py", "python3"}, "#", "pytest"},
	JavaScript: {"JavaScript", []string{".js", ".mjs", ".cjs", ".jsx"}, []string{"javascript", "js", "jsx", "node"}, "//", "jest"},
	TypeScript: {"TypeScript", []string{".ts", ".tsx"}, []string{"typescript", "ts", "tsx"}, "//", "jest"},
	Java:       {"Java", []string{".java"}, []string{"java"}, "//", "junit5"},
	Rust:       {"Rust", []string{".rs"}, []string{"rust", "rs"}, "//", "cargo test"},
}

// aliases — допустимые написания языка в конфигурации.
var aliases = map[string]Language{
	"go": Go, "golang": Go,
	"python": Python, "py": Python, "python3": Python,
	"javascript": JavaScript, "js": JavaScript, "node": JavaScript, "nodejs": JavaScript,
	"typescript": TypeScript, "ts": TypeScript,
	"java": Java,
	"rust": Rust, "rs": Rust,
}

// AllLanguages возвращает поддерживаемые языки в стабильном порядке.
func AllLanguages() []Language {
	return []Language{Go, Python, JavaScript, TypeScript, Java, Rust}
}

// ParseLanguage разбирает название языка (регистр и пробелы не важны,
// допустимы алиасы js, ts, py, golang, rs). Пустая строка — не ошибка:
// возвращается пустой язык, то есть «не задан».
func ParseLanguage(s string) (Language, error) {
	key := strings.ToLower(strings.TrimSpace(s))
	if key == "" {
		return "", nil
	}
	if l, ok := aliases[key]; ok {
		return l, nil
	}
	names := make([]string, 0, len(languageInfo))
	for _, l := range AllLanguages() {
		names = append(names, string(l))
	}
	return "", fmt.Errorf("domain: неизвестный язык %q (поддерживаются: %s)", s, strings.Join(names, ", "))
}

// Valid сообщает, поддерживается ли язык.
func (l Language) Valid() bool { _, ok := languageInfo[l]; return ok }

// String возвращает идентификатор языка.
func (l Language) String() string { return string(l) }

// Info возвращает справочные данные; для неизвестного языка — данные
// DefaultLanguage.
func (l Language) Info() LanguageInfo {
	if info, ok := languageInfo[l]; ok {
		return info
	}
	return languageInfo[DefaultLanguage]
}

// Extension возвращает основное расширение файлов языка («.go»).
func (l Language) Extension() string { return l.Info().Extensions[0] }

// LanguageByFenceTag возвращает язык по тегу fenced-блока (```py).
func LanguageByFenceTag(tag string) (Language, bool) {
	tag = strings.ToLower(strings.TrimSpace(tag))
	for _, l := range AllLanguages() {
		for _, t := range languageInfo[l].FenceTags {
			if t == tag {
				return l, true
			}
		}
	}
	return "", false
}

// LanguageByFilename возвращает язык по расширению имени файла.
func LanguageByFilename(name string) (Language, bool) {
	ext := strings.ToLower(filepath.Ext(name))
	if ext == "" {
		return "", false
	}
	for _, l := range AllLanguages() {
		for _, e := range languageInfo[l].Extensions {
			if e == ext {
				return l, true
			}
		}
	}
	return "", false
}

// marker — файл-признак языка проекта. Порядок в markers — приоритет:
// в проекте с go.mod и package.json (JS только для сборки фронтенда)
// побеждает Go.
type marker struct {
	file string
	lang Language
}

var markers = []marker{
	{"go.mod", Go},
	{"Cargo.toml", Rust},
	{"pom.xml", Java},
	{"build.gradle", Java},
	{"build.gradle.kts", Java},
	{"package.json", JavaScript}, // уточняется до TypeScript ниже
	{"requirements.txt", Python},
	{"pyproject.toml", Python},
	{"setup.py", Python},
	{"Pipfile", Python},
}

// DetectLanguage определяет язык проекта в директории dir по файлам:
// go.mod → Go, package.json → JavaScript (TypeScript, если есть
// tsconfig.json), requirements.txt/pyproject.toml → Python,
// pom.xml/build.gradle → Java, Cargo.toml → Rust. Если маркеров нет,
// выбирается язык, исходников которого в корне больше. Если язык
// определить не удалось (или директории нет) — возвращается пустой язык.
func DetectLanguage(dir string) Language {
	for _, m := range markers {
		if fileExists(filepath.Join(dir, m.file)) {
			if m.lang == JavaScript && fileExists(filepath.Join(dir, "tsconfig.json")) {
				return TypeScript
			}
			return m.lang
		}
	}
	return detectByExtensions(dir)
}

// detectByExtensions выбирает язык по преобладанию расширений файлов
// в корне директории (при равенстве — по порядку AllLanguages).
func detectByExtensions(dir string) Language {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	counts := map[Language]int{}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if l, ok := LanguageByFilename(e.Name()); ok {
			counts[l]++
		}
	}
	var best Language
	bestN := 0
	for _, l := range AllLanguages() { // порядок задаёт приоритет при равенстве
		if counts[l] > bestN {
			best, bestN = l, counts[l]
		}
	}
	return best
}

func fileExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}
