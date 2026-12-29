package desktop

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// repoPath — путь от файла теста к корню репозитория (internal/desktop → ..).
func repoPath(t *testing.T, rel ...string) string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	require.True(t, ok, "runtime.Caller")
	root := filepath.Dir(filepath.Dir(thisFile)) // internal/desktop → корень
	return filepath.Join(append([]string{root}, rel...)...)
}

// readIfExists — файл или пропуск: тест не должен ломать сборку из подкаталога.
func readIfExists(t *testing.T, path string) (string, bool) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", false
		}
		require.NoError(t, err)
	}
	return string(data), true
}

// TestStubBackgroundMatchesCSS — фон страницы-заглушки совпадает с --bg
// интерфейса в светлой и тёмной теме. Расхождение = вспышка при переадресации.
func TestStubBackgroundMatchesCSS(t *testing.T) {
	stub, ok := readIfExists(t, repoPath(t, "cmd", "workplace-desktop", "frontend", "dist", "index.html"))
	if !ok {
		t.Skip("заглушка не найдена (тест из подкаталога)")
	}
	css, ok := readIfExists(t, repoPath(t, "internal", "web", "static", "style.css"))
	if !ok {
		t.Skip("style.css не найден")
	}

	lower := strings.ToLower(stub)
	assert.Contains(t, lower, StubBackgroundLight, "заглушка: светлый фон")
	assert.Contains(t, lower, StubBackgroundDark, "заглушка: тёмный фон")

	// Светлая тема: первый --bg в :root.
	light := regexp.MustCompile(`--bg:\s*(#[0-9a-fA-F]{6})`).FindStringSubmatch(css)
	require.Len(t, light, 2, "в style.css нет переменной --bg")
	assert.Equal(t, strings.ToLower(StubBackgroundLight), strings.ToLower(light[1]),
		"--bg светлой темы разошёлся с фоном заглушки")

	// Тёмная тема: ближайший --bg после prefers-color-scheme: dark.
	dark := regexp.MustCompile(`(?s)prefers-color-scheme:\s*dark.*?--bg:\s*(#[0-9a-fA-F]{6})`).FindStringSubmatch(css)
	require.Len(t, dark, 2, "в style.css нет тёмной темы")
	assert.Equal(t, strings.ToLower(StubBackgroundDark), strings.ToLower(dark[1]),
		"--bg тёмной темы разошёлся с фоном заглушки")
}

// TestParseHexColor — разбор цвета для options.RGBA.
func TestParseHexColor(t *testing.T) {
	r, g, b, err := ParseHexColor(StubBackgroundLight)
	require.NoError(t, err)
	assert.Equal(t, uint8(0xf6), r)
	assert.Equal(t, uint8(0xf7), g)
	assert.Equal(t, uint8(0xf9), b)

	r, g, b, err = ParseHexColor("#1f2124")
	require.NoError(t, err)
	assert.Equal(t, []uint8{0x1f, 0x21, 0x24}, []uint8{r, g, b})

	_, _, _, err = ParseHexColor("#fff")
	assert.Error(t, err, "короткая форма не поддерживается")
	_, _, _, err = ParseHexColor("")
	assert.Error(t, err)
}
