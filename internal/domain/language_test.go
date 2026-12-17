package domain

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// touch создаёт пустые файлы в dir.
func touch(t *testing.T, dir string, names ...string) {
	t.Helper()
	for _, n := range names {
		require.NoError(t, os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o644))
	}
}

func TestLanguageDetection(t *testing.T) {
	dir := t.TempDir()
	touch(t, dir, "go.mod")

	lang := DetectLanguage(dir)
	assert.Equal(t, Go, lang)
}

func TestDetectLanguageByMarkers(t *testing.T) {
	tests := []struct {
		name  string
		files []string
		want  Language
	}{
		{"package.json", []string{"package.json"}, JavaScript},
		{"package.json + tsconfig", []string{"package.json", "tsconfig.json"}, TypeScript},
		{"requirements.txt", []string{"requirements.txt"}, Python},
		{"pyproject.toml", []string{"pyproject.toml"}, Python},
		{"pom.xml", []string{"pom.xml"}, Java},
		{"build.gradle.kts", []string{"build.gradle.kts"}, Java},
		{"Cargo.toml", []string{"Cargo.toml"}, Rust},
		{"go.mod главнее package.json", []string{"package.json", "go.mod"}, Go},
		{"package.json главнее requirements.txt", []string{"requirements.txt", "package.json"}, JavaScript},
		{"по расширениям: больше .py", []string{"a.py", "b.py", "c.go"}, Python},
		{"пустая директория", nil, ""},
		{"только README", []string{"README.md"}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			touch(t, dir, tc.files...)
			assert.Equal(t, tc.want, DetectLanguage(dir))
		})
	}
}

func TestDetectLanguageMissingDir(t *testing.T) {
	assert.Equal(t, Language(""), DetectLanguage(filepath.Join(t.TempDir(), "нет-такой")))
}

func TestParseLanguage(t *testing.T) {
	ok := map[string]Language{
		"go": Go, "Golang": Go, " python ": Python, "py": Python,
		"JS": JavaScript, "javascript": JavaScript, "ts": TypeScript,
		"java": Java, "Rust": Rust, "rs": Rust, "": "",
	}
	for in, want := range ok {
		got, err := ParseLanguage(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, got, in)
	}

	_, err := ParseLanguage("cobol")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cobol")
	assert.Contains(t, err.Error(), "rust")
}

func TestLanguageInfo(t *testing.T) {
	for _, l := range AllLanguages() {
		assert.True(t, l.Valid(), l)
		assert.NotEmpty(t, l.Extension(), l)
		assert.NotEmpty(t, l.Info().TestFramework, l)
	}
	assert.False(t, Language("cobol").Valid())
	// Неизвестный язык ведёт себя как язык по умолчанию.
	assert.Equal(t, ".go", Language("cobol").Extension())
	assert.Equal(t, ".py", Python.Extension())
	assert.Equal(t, "#", Python.Info().CommentStart)
}

func TestLanguageLookups(t *testing.T) {
	l, ok := LanguageByFenceTag("PY")
	assert.True(t, ok)
	assert.Equal(t, Python, l)

	_, ok = LanguageByFenceTag("bash")
	assert.False(t, ok)

	l, ok = LanguageByFilename("src/App.TSX")
	assert.True(t, ok)
	assert.Equal(t, TypeScript, l)

	_, ok = LanguageByFilename("README")
	assert.False(t, ok)
}
