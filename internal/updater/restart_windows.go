//go:build windows

package updater

import (
	"os"
	"os/exec"
)

// restart запускает восстановленный бинарник новым процессом и завершает
// текущий: замещение процесса через exec на Windows недоступно.
func (u *Updater) restart(path string) error {
	cmd := exec.Command(path, os.Args[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	os.Exit(0)
	return nil
}
