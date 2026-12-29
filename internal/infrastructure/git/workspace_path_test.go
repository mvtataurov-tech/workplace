package git

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// SetPath переключает менеджер на репозиторий в другой директории
// (перепривязка при переключении воркспейса).
func TestGitManagerSetPath(t *testing.T) {
	g := NewGitManager("/projects/a")
	assert.Equal(t, "/projects/a", g.Path())

	g.SetPath("/projects/b")
	assert.Equal(t, "/projects/b", g.Path())

	// Команды выполняются в новом каталоге: IsRepo на не-репозитории — false,
	// а не паника и не старый путь.
	assert.False(t, g.IsRepo())
}
