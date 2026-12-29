package crypto

import (
	"testing"
)

// benchSalt — фиксированная соль для бенчмарков.
func benchSalt() []byte {
	salt := make([]byte, saltSize)
	for i := range salt {
		salt[i] = byte(i)
	}
	return salt
}

// BenchmarkDeriveKey — стоимость KDF. Argon2id с 64 MiB выполняется на каждое
// чтение и запись конфига (а в handlePutSettings дважды: ReadFileConfig +
// LoadConfig), поэтому деградация здесь видна пользователю как тормоз окна.
func BenchmarkDeriveKey(b *testing.B) {
	salt := benchSalt()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = DeriveKey("master-password", salt)
	}
}

// BenchmarkEncryptString — полный конверт: соль + Argon2id + AES-GCM.
func BenchmarkEncryptString(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := EncryptString("sk-secret-key", "master-password"); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkDecryptString — то же на чтении: KDF + расшифровка.
func BenchmarkDecryptString(b *testing.B) {
	envelope, err := EncryptString("sk-secret-key", "master-password")
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := DecryptString(envelope, "master-password"); err != nil {
			b.Fatal(err)
		}
	}
}
