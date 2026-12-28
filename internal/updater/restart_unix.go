//go:build !windows

package updater

import (
	"os"
	"syscall"
)

// restart замещает текущий процесс бинарником path. Возвращает только
// ошибку exec: при успехе управление не возвращается.
func (u *Updater) restart(path string) error {
	return syscall.Exec(path, os.Args, os.Environ())
}
