// Тесты безопасности safeJoin: path traversal в именах файлов от LLM,
// symlink-побег за пределы целевой директории (ErrPathTraversal) и
// валидация OS-уровня имён (зарезервированные устройства Win32,
// недопустимые символы).
package app

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// TestSafeJoin_Lexical — лексический уровень: «..», абсолютные пути и мусорные
// имена отклоняются, обычный путь склеивается.
func TestSafeJoin_Lexical(t *testing.T) {
	dir := t.TempDir()

	for _, bad := range []string{"../evil.go", "../../etc/passwd", "/etc/passwd", "..", ".", "  "} {
		_, err := safeJoin(dir, bad)
		assert.ErrorIs(t, err, ErrPathTraversal, "имя %q должно отклоняться", bad)
	}

	p, err := safeJoin(dir, "src/utils/helper.go")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dir, "src/utils/helper.go"), p)
}

// TestSafeJoin_SymlinkEscape — symlink-уровень: подкаталог dir, оказавшийся
// symlink'ом на цель ВНЕ dir, отклоняется — и когда файл ещё не существует,
// и когда он уже является symlink'ом наружу.
func TestSafeJoin_SymlinkEscape(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink-тест требует unix (на Windows нужны права SeCreateSymbolicLink)")
	}

	base := t.TempDir()    // целевая директория генерации
	outside := t.TempDir() // «чужая» директория рядом (sibling) — цель побега
	require.NotEqual(t, base, outside)

	// Подкаталог base/evil — symlink на директорию снаружи.
	require.NoError(t, os.Symlink(outside, filepath.Join(base, "evil")))

	// 1. Файл ещё не существует, но промежуточный каталог — symlink наружу:
	//    резолв ближайшего предка (base/evil) даёт путь вне base.
	_, err := safeJoin(base, "evil/payload.go")
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrPathTraversal)

	// 2. Файл существует и сам является symlink'ом на цель снаружи.
	leak := filepath.Join(outside, "leak.go")
	require.NoError(t, os.WriteFile(leak, []byte("package main\n"), 0o644))
	_, err = safeJoin(base, "evil/leak.go")
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrPathTraversal)

	// 3. Обычный путь внутри dir по-прежнему проходит.
	p, err := safeJoin(base, "src/main.go")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(base, "src/main.go"), p)
}

// TestSafeJoin_OSReservedNames — валидация имён на уровне ОС: зарезервированные
// имена устройств Win32 (CON, PRN, AUX, NUL, COM1–COM9, LPT1–LPT9) и
// недопустимые символы в именах файлов из ответа LLM. Правило reserved
// names проверяется с явным GOOS=windows (детерминированно на любой
// хост-ОС через validateFileName), на уровне safeJoin/GenerateCode —
// по runtime.GOOS.
func TestSafeJoin_OSReservedNames(t *testing.T) {
	t.Parallel()

	t.Run("зарезервированные имена (семантика GOOS=windows)", func(t *testing.T) {
		t.Parallel()

		rejected := []string{
			"NUL.go", "con.txt", "CON", "prn.log", "AUX.go",
			"COM1.go", "COM9.txt", "LPT1.go", "LPT9.log",
			"con.txt.exe", // Win32 сопоставляет имя до ПЕРВОЙ точки
			"CON/main.go", // зарезервированное имя в сегменте директории
			"src/nul.go",
		}
		for _, name := range rejected {
			assert.ErrorIs(t, validateFileName(name, "windows"), ErrPathTraversal,
				"имя %q должно отклоняться на Windows", name)
		}

		allowed := []string{
			"main.go", "utils/helper.go", "a.b.c.go", "notes.txt",
			"console.go",  // CONSOLE — не CON
			"null.go",     // NUL — не NULL
			"conftest.go", // префикс, а не точное совпадение
			"auxiliary.go",
			"com10.go", "lpt0.go", // зарезервированы только COM1–COM9 / LPT1–LPT9
		}
		for _, name := range allowed {
			assert.NoError(t, validateFileName(name, "windows"), "имя %q должно проходить", name)
			assert.NoError(t, validateFileName(name, "linux"), "имя %q должно проходить на Linux", name)
		}
	})

	t.Run("недопустимые символы", func(t *testing.T) {
		t.Parallel()

		// Управляющие символы (NUL-байт, ANSI-эскап, перевод строки) —
		// отклоняются на любой ОС.
		for _, name := range []string{"fi\x00le.go", "esc\x1b[0m.go", "two\nlines.go"} {
			for _, goos := range []string{"windows", "linux", "darwin"} {
				assert.ErrorIs(t, validateFileName(name, goos), ErrPathTraversal,
					"имя %q должно отклоняться на %s", name, goos)
			}
		}

		// Набор Windows: < > : " | ? * — на Linux это легальные символы.
		for _, name := range []string{`fi*le.go`, `fi?le.go`, `qu"ote.go`, `fi<le.go`, `fi>le.go`, `fi|le.go`, `fi:le.go`} {
			assert.ErrorIs(t, validateFileName(name, "windows"), ErrPathTraversal, "имя %q", name)
			assert.NoError(t, validateFileName(name, "linux"), "имя %q легально на Linux", name)
		}

		// Хвостовая точка/пробел в сегменте: Win32 молча отбрасывает их.
		assert.ErrorIs(t, validateFileName("main.go.", "windows"), ErrPathTraversal)
		assert.ErrorIs(t, validateFileName("utils /helper.go", "windows"), ErrPathTraversal)
		assert.NoError(t, validateFileName("main.go ", "linux"))
	})

	t.Run("safeJoin: хостовая ОС", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()

		// Управляющий символ отклоняется на любой ОС.
		_, err := safeJoin(dir, "fi\x00le.go")
		assert.ErrorIs(t, err, ErrPathTraversal)

		if runtime.GOOS == "windows" {
			for _, bad := range []string{"NUL.go", "con.txt", "COM1.go", `fi?le.go`} {
				_, err := safeJoin(dir, bad)
				assert.ErrorIs(t, err, ErrPathTraversal, "имя %q", bad)
			}
		} else {
			// На Linux NUL.go — легальное имя: safeJoin не должен его ломать.
			p, err := safeJoin(dir, "NUL.go")
			require.NoError(t, err)
			assert.Equal(t, filepath.Join(dir, "NUL.go"), p)
		}
	})

	t.Run("GenerateCode: небезопасное имя из ответа LLM", func(t *testing.T) {
		t.Parallel()

		// Управляющий символ в имени — отклоняется на любой ОС; ошибка
		// пробрасывается как есть, до Commit не доходим.
		f := newGenFixture(t, "```go\n// filename: bad\x00name.go\npackage main\n```", nil)
		err := f.gen.GenerateCode("story_001")
		require.Error(t, err)
		assert.ErrorIs(t, err, ErrPathTraversal)
		f.git.AssertNotCalled(t, "Commit", mock.Anything, mock.Anything)

		// Зарезервированное имя NUL.go — та же ошибка на Windows.
		if runtime.GOOS == "windows" {
			f2 := newGenFixture(t, "```go\n// filename: NUL.go\npackage main\n```", nil)
			err = f2.gen.GenerateCode("story_001")
			require.Error(t, err)
			assert.ErrorIs(t, err, ErrPathTraversal)
			f2.git.AssertNotCalled(t, "Commit", mock.Anything, mock.Anything)
		}
	})
}
