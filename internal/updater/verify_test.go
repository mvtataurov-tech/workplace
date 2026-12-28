package updater

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"testing"

	"github.com/jedisct1/go-minisign"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testKeyPair генерирует фейковую пару ключей minisign (Ed25519) для тестов.
// Возвращает публичный ключ в формате второй строки .pub-файла и секретный
// ключ для подписи тестовых данных.
func testKeyPair(t *testing.T) (string, minisign.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	var keyID [8]byte
	_, _ = rand.Read(keyID[:])
	sk := minisign.PrivateKey{SignatureAlgorithm: [2]byte{'E', 'd'}, KeyId: keyID}
	copy(sk.SecretKey[:], priv)
	raw := make([]byte, 0, 42)
	raw = append(raw, 'E', 'd')
	raw = append(raw, keyID[:]...)
	raw = append(raw, pub...)
	return base64.StdEncoding.EncodeToString(raw), sk
}

// signData подписывает данные фейковым ключом и возвращает файл .minisig.
func signData(t *testing.T, sk minisign.PrivateKey, data []byte) []byte {
	t.Helper()
	sig, err := sk.Sign(data, minisign.SignOptions{TrustedComment: "test signature"})
	require.NoError(t, err)
	return sig.Encode()
}

func TestVerifySignature(t *testing.T) {
	pub, sk := testKeyPair(t)
	data := []byte("содержимое бинарника релиза")
	sig := signData(t, sk, data)

	t.Run("валидная подпись", func(t *testing.T) {
		require.NoError(t, verifySignature(pub, data, sig))
	})

	t.Run("hashed-подпись (рекомендуемый режим minisign)", func(t *testing.T) {
		hashed, err := sk.Sign(data, minisign.SignOptions{Hashed: true, TrustedComment: "test"})
		require.NoError(t, err)
		require.NoError(t, verifySignature(pub, data, hashed.Encode()))
	})

	t.Run("подменённый бинарник", func(t *testing.T) {
		err := verifySignature(pub, []byte("подменённое содержимое"), sig)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "подпись релиза недействительна")
	})

	t.Run("чужой ключ", func(t *testing.T) {
		otherPub, _ := testKeyPair(t)
		require.Error(t, verifySignature(otherPub, data, sig))
	})

	t.Run("пустой ключ — fail-closed", func(t *testing.T) {
		err := verifySignature("", data, sig)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "обновление запрещено")
	})

	t.Run("мусор вместо подписи", func(t *testing.T) {
		require.Error(t, verifySignature(pub, data, []byte("not a signature")))
	})

	t.Run("некорректный публичный ключ", func(t *testing.T) {
		require.Error(t, verifySignature("%%%not-base64%%%", data, sig))
	})
}
