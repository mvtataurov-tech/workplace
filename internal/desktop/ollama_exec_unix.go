//go:build !windows

// ollama_exec_unix.go — платформенные атрибуты запуска субпроцесса на Unix/macOS.
package desktop

import "os/exec"

// setPlatformProcAttr — на Unix специфичных атрибутов запуска нет: сигналы
// доставляются по PID (SIGINT/SIGKILL в Stop), консольного окна прятать нечего.
func setPlatformProcAttr(cmd *exec.Cmd) {}
