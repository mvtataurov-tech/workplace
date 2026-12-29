package llm

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/crypto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSaveConfigEncryptsAPIKey — на диск ключ попадает зашифрованным,
// загрузка и чтение файла возвращают исходный ключ.
func TestSaveConfigEncryptsAPIKey(t *testing.T) {
	t.Setenv(EnvMasterPassword, "test-master")
	t.Setenv(EnvAPIKey, "")
	path := filepath.Join(t.TempDir(), "llm.json")

	in := Config{Endpoint: "http://localhost:1234/v1", APIKey: "sk-secret", Model: "m"}
	require.NoError(t, SaveConfig(path, in))

	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "sk-secret", "открытый ключ не должен попасть на диск")
	var onDisk struct {
		APIKey string `json:"apiKey"`
	}
	require.NoError(t, json.Unmarshal(raw, &onDisk))
	assert.True(t, crypto.IsEncrypted(onDisk.APIKey), "apiKey хранится конвертом enc:v1:")

	out, err := ReadFileConfig(path)
	require.NoError(t, err)
	assert.Equal(t, "sk-secret", out.APIKey)

	loaded, err := LoadConfig(path)
	require.NoError(t, err)
	assert.Equal(t, "sk-secret", loaded.APIKey)

	// Повторное сохранение расшифрованного конфига не ломает ключ.
	require.NoError(t, SaveConfig(path, out))
	loaded, err = LoadConfig(path)
	require.NoError(t, err)
	assert.Equal(t, "sk-secret", loaded.APIKey)
}

// TestLoadConfigEncryptedWrongPassword — неверный мастер-пароль даёт
// ErrDecryptionFailed, чтобы UI мог запросить пароль заново.
func TestLoadConfigEncryptedWrongPassword(t *testing.T) {
	t.Setenv(EnvAPIKey, "")
	path := filepath.Join(t.TempDir(), "llm.json")

	t.Setenv(EnvMasterPassword, "password-a")
	require.NoError(t, SaveConfig(path, Config{Endpoint: "http://h/v1", APIKey: "sk-secret", Model: "m"}))

	t.Setenv(EnvMasterPassword, "password-b")
	_, err := LoadConfig(path)
	assert.ErrorIs(t, err, crypto.ErrDecryptionFailed)
	_, err = ReadFileConfig(path)
	assert.ErrorIs(t, err, crypto.ErrDecryptionFailed)
	_, err = LoadConfigOptional(path)
	assert.ErrorIs(t, err, crypto.ErrDecryptionFailed)
}

// TestLoadConfigEnvAPIKeyBeatsBadPassword — ключ задан через окружение, а в
// файле конверт с чужим мастер-паролем: окружение важнее файла, поэтому
// LoadConfig не падает. ReadFileConfig (без знания об окружении) — падает.
func TestLoadConfigEnvAPIKeyBeatsBadPassword(t *testing.T) {
	path := filepath.Join(t.TempDir(), "llm.json")

	t.Setenv(EnvMasterPassword, "password-a")
	require.NoError(t, SaveConfig(path, Config{Endpoint: "http://h/v1", APIKey: "sk-file", Model: "m"}))

	t.Setenv(EnvMasterPassword, "password-b")
	t.Setenv(EnvAPIKey, "env-key")

	cfg, err := LoadConfig(path)
	require.NoError(t, err, "нерасшифруемый ключ в файле не должен ронять загрузку")
	assert.Equal(t, "env-key", cfg.APIKey)

	_, err = ReadFileConfig(path)
	assert.ErrorIs(t, err, crypto.ErrDecryptionFailed, "чтение только файла об ошибке знает")
}

// TestLoadConfigPlaintextKeyCompat — файлы с открытым ключом (созданные до
// шифрования) читаются без изменений и не требуют мастер-пароля.
func TestLoadConfigPlaintextKeyCompat(t *testing.T) {
	t.Setenv(EnvAPIKey, "")
	t.Setenv(EnvMasterPassword, "любой-пароль")
	path := filepath.Join(t.TempDir(), "llm.json")
	require.NoError(t, os.WriteFile(path, []byte(`{"endpoint":"http://h/v1","apiKey":"plain-key","model":"m"}`), 0o600))

	cfg, err := LoadConfig(path)
	require.NoError(t, err)
	assert.Equal(t, "plain-key", cfg.APIKey)

	fileCfg, err := ReadFileConfig(path)
	require.NoError(t, err)
	assert.Equal(t, "plain-key", fileCfg.APIKey)
}

// TestEnvAPIKeyOverridesEncryptedFile — переменная окружения важнее
// зашифрованного ключа в файле.
func TestEnvAPIKeyOverridesEncryptedFile(t *testing.T) {
	t.Setenv(EnvMasterPassword, "test-master")
	path := filepath.Join(t.TempDir(), "llm.json")
	require.NoError(t, SaveConfig(path, Config{Endpoint: "http://h/v1", APIKey: "file-key", Model: "m"}))

	t.Setenv(EnvAPIKey, "env-key")
	cfg, err := LoadConfig(path)
	require.NoError(t, err)
	assert.Equal(t, "env-key", cfg.APIKey)
}

// TestSaveConfigEmptyAPIKey — пустой ключ не шифруется и не требует пароля.
func TestSaveConfigEmptyAPIKey(t *testing.T) {
	t.Setenv(EnvMasterPassword, "")
	path := filepath.Join(t.TempDir(), "llm.json")
	require.NoError(t, SaveConfig(path, Config{Endpoint: "http://h/v1", Model: "m"}))

	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "enc:v1:")
}

// TestMasterPasswordMachineIDFallback — без переменной окружения
// используется идентификатор машины; сохранение и загрузка работают.
func TestMasterPasswordMachineIDFallback(t *testing.T) {
	t.Setenv(EnvMasterPassword, "")
	t.Setenv(EnvAPIKey, "")
	dir := t.TempDir()
	idFile := filepath.Join(dir, "machine-id")
	require.NoError(t, os.WriteFile(idFile, []byte("test-machine-id\n"), 0o644))
	overrideMachineIDFiles(t, []string{idFile})

	password, err := masterPassword()
	require.NoError(t, err)
	assert.Equal(t, "test-machine-id", password)

	path := filepath.Join(dir, "llm.json")
	require.NoError(t, SaveConfig(path, Config{Endpoint: "http://h/v1", APIKey: "sk-x", Model: "m"}))
	cfg, err := LoadConfig(path)
	require.NoError(t, err)
	assert.Equal(t, "sk-x", cfg.APIKey)
}

// TestMachineIDPlatformFallback — файлов Linux нет, работает платформенный
// источник (IOPlatformUUID на macOS, MachineGuid на Windows).
func TestMachineIDPlatformFallback(t *testing.T) {
	t.Setenv(EnvMasterPassword, "")
	overrideMachineIDFiles(t, []string{filepath.Join(t.TempDir(), "none")})
	platformMachineID = func() (string, error) { return "mac-platform-uuid", nil }

	id, err := machineID()
	require.NoError(t, err)
	assert.Equal(t, "mac-platform-uuid", id)

	password, err := masterPassword()
	require.NoError(t, err)
	assert.Equal(t, "mac-platform-uuid", password)
}

// TestMasterPasswordUnavailable — нет ни пароля, ни идентификатора машины:
// понятная ошибка вместо шифрования пустым паролем.
func TestMasterPasswordUnavailable(t *testing.T) {
	t.Setenv(EnvMasterPassword, "")
	overrideMachineIDFiles(t, []string{filepath.Join(t.TempDir(), "none")})

	_, err := masterPassword()
	assert.ErrorContains(t, err, EnvMasterPassword)

	path := filepath.Join(t.TempDir(), "llm.json")
	assert.Error(t, SaveConfig(path, Config{APIKey: "sk-x"}))

	require.NoError(t, os.WriteFile(path, []byte(`{"apiKey":"`+"enc:v1:abcd"+`"}`), 0o600))
	_, err = LoadConfig(path)
	assert.ErrorContains(t, err, EnvMasterPassword)
}

// TestEncryptAPIKeyPassthrough — пустое и уже зашифрованное значения
// не шифруются повторно и не требуют мастер-пароля.
func TestEncryptAPIKeyPassthrough(t *testing.T) {
	t.Setenv(EnvMasterPassword, "")
	overrideMachineIDFiles(t, []string{filepath.Join(t.TempDir(), "none")})

	got, err := encryptAPIKey("")
	require.NoError(t, err)
	assert.Equal(t, "", got)

	envelope, err := crypto.EncryptString("sk-secret", "some-password")
	require.NoError(t, err)
	got, err = encryptAPIKey(envelope)
	require.NoError(t, err)
	assert.Equal(t, envelope, got, "конверт не шифруется ещё раз")

	got, err = decryptAPIKey("plain-key")
	require.NoError(t, err)
	assert.Equal(t, "plain-key", got, "открытый ключ проходит без расшифровки")
}

// overrideMachineIDFiles подменяет источники идентификатора машины на время теста:
// и список файлов, и платформенный источник. Без второго подмаза fallback нашёл бы
// настоящую машину (ioreg/reg query), и поведение теста зависело бы от ОС.
func overrideMachineIDFiles(t *testing.T, files []string) {
	t.Helper()
	oldFiles, oldPlatform := machineIDFiles, platformMachineID
	machineIDFiles = files
	platformMachineID = func() (string, error) { return "", errors.New("платформенный источник недоступен (тест)") }
	t.Cleanup(func() {
		machineIDFiles, platformMachineID = oldFiles, oldPlatform
	})
}
