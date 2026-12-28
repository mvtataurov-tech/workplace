package crypto

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var testSalt = []byte("0123456789abcdef")

func TestDeriveKey(t *testing.T) {
	key := DeriveKey("master-password", testSalt)
	assert.Len(t, key, keySize)
	assert.Equal(t, key, DeriveKey("master-password", testSalt), "детерминирован при тех же пароле и соли")
	assert.NotEqual(t, key, DeriveKey("other-password", testSalt), "другой пароль — другой ключ")
	assert.NotEqual(t, key, DeriveKey("master-password", []byte("another-salt-16b")), "другая соль — другой ключ")
}

func TestEncryptDecryptRoundTrip(t *testing.T) {
	key := DeriveKey("master-password", testSalt)
	for _, plaintext := range [][]byte{
		nil,
		{},
		[]byte("sk-secret"),
		bytes.Repeat([]byte("я"), 1000),
	} {
		ciphertext, err := Encrypt(plaintext, key)
		require.NoError(t, err)
		assert.False(t, bytes.Contains(ciphertext, plaintext) && len(plaintext) > 0, "открытый текст не виден в шифротексте")

		got, err := Decrypt(ciphertext, key)
		require.NoError(t, err)
		assert.True(t, bytes.Equal(plaintext, got), "round trip")
	}
}

func TestEncryptRandomNonce(t *testing.T) {
	key := DeriveKey("master-password", testSalt)
	a, err := Encrypt([]byte("same"), key)
	require.NoError(t, err)
	b, err := Encrypt([]byte("same"), key)
	require.NoError(t, err)
	assert.NotEqual(t, a, b, "случайный nonce даёт разные шифротексты")
	assert.Len(t, a, len("same")+nonceSize+16, "nonce + текст + GCM-тег")
}

func TestDecryptWrongKey(t *testing.T) {
	key := DeriveKey("master-password", testSalt)
	ciphertext, err := Encrypt([]byte("sk-secret"), key)
	require.NoError(t, err)

	wrong := DeriveKey("wrong-password", testSalt)
	_, err = Decrypt(ciphertext, wrong)
	assert.ErrorIs(t, err, ErrDecryptionFailed, "неверный ключ необратим")
}

func TestDecryptTampered(t *testing.T) {
	key := DeriveKey("master-password", testSalt)
	ciphertext, err := Encrypt([]byte("sk-secret"), key)
	require.NoError(t, err)

	tampered := append([]byte(nil), ciphertext...)
	tampered[len(tampered)-1] ^= 0xFF // портим GCM-тег
	_, err = Decrypt(tampered, key)
	assert.ErrorIs(t, err, ErrDecryptionFailed)

	_, err = Decrypt(ciphertext[:10], key) // короче nonce+тега
	assert.ErrorIs(t, err, ErrDecryptionFailed)

	_, err = Decrypt(nil, key)
	assert.ErrorIs(t, err, ErrDecryptionFailed)
}

func TestEncryptInvalidKeySize(t *testing.T) {
	_, err := Encrypt([]byte("x"), []byte("short"))
	assert.Error(t, err)
	_, err = Decrypt([]byte("x"), []byte("short"))
	assert.Error(t, err)
}

func TestEncryptStringRoundTrip(t *testing.T) {
	const secret = "sk-secret-ключ"
	envelope, err := EncryptString(secret, "master-password")
	require.NoError(t, err)
	assert.True(t, IsEncrypted(envelope))
	assert.True(t, strings.HasPrefix(envelope, envelopePrefix))
	assert.NotContains(t, envelope, secret)

	got, err := DecryptString(envelope, "master-password")
	require.NoError(t, err)
	assert.Equal(t, secret, got)

	again, err := EncryptString(secret, "master-password")
	require.NoError(t, err)
	assert.NotEqual(t, envelope, again, "случайные соль и nonce")

	empty, err := EncryptString("", "master-password")
	require.NoError(t, err)
	got, err = DecryptString(empty, "master-password")
	require.NoError(t, err)
	assert.Equal(t, "", got)
}

func TestDecryptStringWrongPassword(t *testing.T) {
	envelope, err := EncryptString("sk-secret", "master-password")
	require.NoError(t, err)

	_, err = DecryptString(envelope, "wrong-password")
	assert.ErrorIs(t, err, ErrDecryptionFailed, "неверный пароль необратим")
}

func TestDecryptStringBadEnvelope(t *testing.T) {
	envelope, err := EncryptString("sk-secret", "master-password")
	require.NoError(t, err)

	_, err = DecryptString("sk-secret", "master-password") // нет префикса
	assert.Error(t, err)
	assert.False(t, IsEncrypted("sk-secret"))

	_, err = DecryptString(envelopePrefix+"!!!не base64!!!", "master-password")
	assert.ErrorIs(t, err, ErrDecryptionFailed)

	_, err = DecryptString(envelopePrefix, "master-password") // пустой конверт
	assert.ErrorIs(t, err, ErrDecryptionFailed)

	// Повреждённый, но валидный base64: портим последний байт шифротекста.
	blob, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(envelope, envelopePrefix))
	require.NoError(t, err)
	blob[len(blob)-1] ^= 0xFF
	_, err = DecryptString(envelopePrefix+base64.StdEncoding.EncodeToString(blob), "master-password")
	assert.ErrorIs(t, err, ErrDecryptionFailed)
}
