// Package crypto — прозрачное шифрование секретов конфигурации:
// вывод ключа из мастер-пароля через Argon2id и шифрование AES-256-GCM.
// Используется пакетом llm для защиты ключа API в .workplace/llm.json.
package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/argon2"
)

// Параметры вывода ключа и шифрования.
const (
	keySize   = 32 // AES-256
	saltSize  = 16
	nonceSize = 12 // стандартный nonce GCM

	argonTime    = 1
	argonMemory  = 64 * 1024 // KiB
	argonThreads = 4
)

// envelopePrefix — маркер зашифрованного строкового значения.
// Формат: "enc:v1:" + base64(salt || nonce || шифротекст с GCM-тегом).
const envelopePrefix = "enc:v1:"

// ErrDecryptionFailed — расшифровка не удалась: неверный мастер-пароль
// или повреждённые данные. По этой ошибке UI может запросить пароль заново.
var ErrDecryptionFailed = errors.New("crypto: расшифровка не удалась: неверный мастер-пароль или повреждённые данные")

// DeriveKey выводит 32-байтовый ключ из пароля и соли через Argon2id
// (time=1, memory=64 MiB, threads=4).
func DeriveKey(password string, salt []byte) []byte {
	return argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, keySize)
}

// Encrypt шифрует данные AES-GCM. Результат: nonce (12 байт) || шифротекст
// с тегом аутентификации. Ключ должен быть 16/24/32 байта (обычно 32 из
// DeriveKey).
func Encrypt(plaintext, key []byte) ([]byte, error) {
	gcm, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, fmt.Errorf("crypto: генерация nonce: %w", err)
	}
	return gcm.Seal(nonce, nonce, plaintext, nil), nil
}

// Decrypt расшифровывает данные, полученные Encrypt. При неверном ключе
// или повреждённых данных возвращает ErrDecryptionFailed.
func Decrypt(ciphertext, key []byte) ([]byte, error) {
	gcm, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	if len(ciphertext) < gcm.NonceSize()+gcm.Overhead() {
		return nil, ErrDecryptionFailed
	}
	nonce, ct := ciphertext[:gcm.NonceSize()], ciphertext[gcm.NonceSize():]
	plaintext, err := gcm.Open(nil, nonce, ct, nil)
	if err != nil {
		return nil, ErrDecryptionFailed
	}
	return plaintext, nil
}

func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("crypto: ключ AES: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("crypto: GCM: %w", err)
	}
	return gcm, nil
}

// IsEncrypted сообщает, является ли значение зашифрованным конвертом
// (имеет префикс envelopePrefix).
func IsEncrypted(value string) bool {
	return strings.HasPrefix(value, envelopePrefix)
}

// EncryptString шифрует строку мастер-паролем: случайная соль, Argon2id,
// AES-GCM. Результат пригоден для хранения в строковом поле JSON.
func EncryptString(plaintext, password string) (string, error) {
	salt := make([]byte, saltSize)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("crypto: генерация соли: %w", err)
	}
	ct, err := Encrypt([]byte(plaintext), DeriveKey(password, salt))
	if err != nil {
		return "", err
	}
	blob := make([]byte, 0, saltSize+len(ct))
	blob = append(blob, salt...)
	blob = append(blob, ct...)
	return envelopePrefix + base64.StdEncoding.EncodeToString(blob), nil
}

// DecryptString расшифровывает значение, полученное EncryptString.
// Неверный пароль или повреждённый конверт дают ErrDecryptionFailed;
// значение без префикса шифротекста — ошибку формата.
func DecryptString(envelope, password string) (string, error) {
	if !IsEncrypted(envelope) {
		return "", fmt.Errorf("crypto: значение не является шифротекстом (ожидается префикс %q)", envelopePrefix)
	}
	blob, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(envelope, envelopePrefix))
	if err != nil {
		return "", fmt.Errorf("%w: некорректный base64", ErrDecryptionFailed)
	}
	if len(blob) < saltSize+nonceSize {
		return "", ErrDecryptionFailed
	}
	salt, ct := blob[:saltSize], blob[saltSize:]
	plaintext, err := Decrypt(ct, DeriveKey(password, salt))
	if err != nil {
		return "", err
	}
	return string(plaintext), nil
}
