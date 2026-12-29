// machineid_other.go — платформенный идентификатор машины для ОС без своего
// источника (Linux покрывается файлами из machineIDFiles в secret.go).
//
//go:build !darwin && !windows

package llm

import "errors"

// defaultPlatformMachineID — нет ни файла, ни платформенного API.
func defaultPlatformMachineID() (string, error) {
	return "", errors.New("платформенного идентификатора машины нет")
}
