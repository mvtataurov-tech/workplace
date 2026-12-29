//go:build windows

// ollama_exec_windows.go — платформенные атрибуты запуска субпроцесса на Windows.
package desktop

import (
	"os/exec"
	"syscall"
)

// setPlatformProcAttr — специфика запуска `ollama serve` из GUI-приложения
// (subsystem windowsgui): CREATE_NO_WINDOW не даёт дочернему процессу аллоцировать
// собственное консольное окно. Без него CreateProcess показывает окно ollama
// на доли секунды при каждом старте движка.
func setPlatformProcAttr(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
}
