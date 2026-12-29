package llm

import (
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/crypto"
)

// EnvMasterPassword — мастер-пароль шифрования ключа API в файле настроек.
// Если не задан, используется идентификатор машины (с предупреждением).
const EnvMasterPassword = "WORKPLACE_MASTER_PASSWORD"

// machineIDFiles — источники системного идентификатора машины на Linux/Unix.
var machineIDFiles = []string{"/etc/machine-id", "/var/lib/dbus/machine-id"}

// platformMachineID — платформенный источник (IOPlatformUUID на macOS,
// MachineGuid на Windows; см. machineid_*.go). В тестах подменяется вместе с
// machineIDFiles, иначе fallback находил бы настоящую машину и поведение теста
// зависело бы от ОС.
var platformMachineID = defaultPlatformMachineID

var machineIDWarnOnce sync.Once

// masterPassword возвращает мастер-пароль: из переменной окружения,
// иначе — идентификатор машины. Если недоступно ни то ни другое, возвращает
// ошибку: шифровать пустым паролем нельзя.
func masterPassword() (string, error) {
	if p := os.Getenv(EnvMasterPassword); p != "" {
		return p, nil
	}
	id, err := machineID()
	if err != nil {
		return "", fmt.Errorf("llm: мастер-пароль не задан (%s), идентификатор машины недоступен: %w", EnvMasterPassword, err)
	}
	machineIDWarnOnce.Do(func() {
		log.Printf("предупреждение: %s не задан — ключ API шифруется идентификатором машины. "+
			"Это скрывает ключ только при просмотре файла на другом устройстве; "+
			"задайте мастер-пароль для полноценной защиты.", EnvMasterPassword)
	})
	return id, nil
}

// machineID — идентификатор машины: сначала файлы Linux/Unix, затем
// платформенный источник (macOS/Windows). Пустой результат не считается успехом.
func machineID() (string, error) {
	if id, err := readMachineIDFile(); err == nil && id != "" {
		return id, nil
	}
	if id, err := platformMachineID(); err == nil && id != "" {
		return id, nil
	}
	return "", errors.New("нет читаемого " + strings.Join(machineIDFiles, " или ") +
		" и платформенного идентификатора")
}

// readMachineIDFile — первый непустой файл из machineIDFiles.
func readMachineIDFile() (string, error) {
	for _, path := range machineIDFiles {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		if id := strings.TrimSpace(string(data)); id != "" {
			return id, nil
		}
	}
	return "", errors.New("нет читаемого " + strings.Join(machineIDFiles, " или "))
}

// encryptAPIKey шифрует открытый ключ для записи в файл настроек.
// Пустое и уже зашифрованное значения проходят без изменений
// (повторное сохранение не шифрует шифротекст ещё раз).
func encryptAPIKey(key string) (string, error) {
	if key == "" || crypto.IsEncrypted(key) {
		return key, nil
	}
	password, err := masterPassword()
	if err != nil {
		return "", err
	}
	enc, err := crypto.EncryptString(key, password)
	if err != nil {
		return "", fmt.Errorf("llm: шифрование apiKey: %w", err)
	}
	return enc, nil
}

// decryptAPIKey расшифровывает ключ из файла настроек. Открытые значения
// (файлы, созданные до появления шифрования) проходят без изменений.
// Неверный мастер-пароль даёт ошибку, совместимую с crypto.ErrDecryptionFailed.
func decryptAPIKey(key string) (string, error) {
	if !crypto.IsEncrypted(key) {
		return key, nil
	}
	password, err := masterPassword()
	if err != nil {
		return "", err
	}
	dec, err := crypto.DecryptString(key, password)
	if err != nil {
		return "", fmt.Errorf("llm: расшифровка apiKey: %w", err)
	}
	return dec, nil
}
