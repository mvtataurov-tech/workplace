// machineid_darwin.go — идентификатор машины macOS: IOPlatformUUID из ioreg.
//
// UUID стабилен между перезагрузками и уникален для машины, поэтому годится
// как fallback мастер-пароля. Читаем через ioreg: IOKit потребовал бы CGO.
//
//go:build darwin

package llm

import (
	"fmt"
	"os/exec"
	"regexp"
	"strings"
)

var platformUUIDRe = regexp.MustCompile(`"IOPlatformUUID"\s*=\s*"([^"]+)"`)

// defaultPlatformMachineID — IOPlatformUUID текущей машины.
func defaultPlatformMachineID() (string, error) {
	out, err := exec.Command("ioreg", "-rd1", "-c", "IOPlatformExpertDevice").Output()
	if err != nil {
		return "", fmt.Errorf("ioreg: %w", err)
	}
	m := platformUUIDRe.FindSubmatch(out)
	if len(m) < 2 || len(strings.TrimSpace(string(m[1]))) == 0 {
		return "", fmt.Errorf("ioreg: IOPlatformUUID не найден в выводе")
	}
	return strings.TrimSpace(string(m[1])), nil
}
