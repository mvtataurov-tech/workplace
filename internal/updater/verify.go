package updater

import (
	"errors"
	"fmt"
	"strings"

	"github.com/jedisct1/go-minisign"
)

// DefaultPublicKey — встроенный публичный ключ minisign (base64, вторая
// строка .pub-файла релизного ключа). Подставляется при сборке релиза:
//
//	go build -ldflags "-X github.com/mvtataurov-tech/workplace/internal/updater.DefaultPublicKey=<ключ>"
//
// Пустой ключ запрещает обновление (fail-closed): бинарник, собранный без
// ключа, не может проверить подпись и не применяет обновления.
var DefaultPublicKey string

// verifySignature проверяет подпись minisig файла .minisig над бинарником.
// Поддерживаются оба режима Ed25519: legacy ("Ed") и hashed ("ED").
func verifySignature(publicKeyB64 string, bin, sig []byte) error {
	if strings.TrimSpace(publicKeyB64) == "" {
		return errors.New("публичный ключ minisign не задан: обновление запрещено (соберите бинарник с DefaultPublicKey)")
	}
	pk, err := minisign.NewPublicKey(strings.TrimSpace(publicKeyB64))
	if err != nil {
		return fmt.Errorf("некорректный публичный ключ minisign: %w", err)
	}
	signature, err := minisign.DecodeSignature(string(sig))
	if err != nil {
		return fmt.Errorf("некорректный файл подписи .minisig: %w", err)
	}
	if ok, err := pk.Verify(bin, signature); !ok {
		return fmt.Errorf("подпись релиза недействительна: %w", err)
	}
	return nil
}
