// Тесты безопасности safeJoin: path traversal в именах файлов от LLM и
// symlink-побег за пределы целевой директории (ErrPathTraversal).
package app

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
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
