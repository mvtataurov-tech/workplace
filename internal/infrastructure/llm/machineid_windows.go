// machineid_windows.go — идентификатор машины Windows: MachineGuid из реестра
// (HKLM\SOFTWARE\Microsoft\Cryptography). Значение задаётся при установке ОС,
// поэтому стабилен и уникален для машины.
//
// Читаем через reg.exe: syscall/registry API потребовали бы больше кода без
// выгоды, а reg есть во всех поддерживаемых версиях.
//
//go:build windows

package llm

import (
	"fmt"
	"os/exec"
	"regexp"
)

var machineGuidRe = regexp.MustCompile(`MachineGuid\s+REG_SZ\s+(\S+)`)

// defaultPlatformMachineID — MachineGuid текущей машины.
func defaultPlatformMachineID() (string, error) {
	out, err := exec.Command("reg", "query", `HKLM\SOFTWARE\Microsoft\Cryptography`, "/v", "MachineGuid").Output()
	if err != nil {
		return "", fmt.Errorf("reg query MachineGuid: %w", err)
	}
	m := machineGuidRe.FindSubmatch(out)
	if len(m) < 2 || len(m[1]) == 0 {
		return "", fmt.Errorf("реестр: MachineGuid не найден в выводе reg query")
	}
	return string(m[1]), nil
}
