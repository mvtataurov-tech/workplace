// Тесты маскирования чувствительных данных (Redaction): три класса секретов
// в RedactSecrets, замаскированные поля Event.Redacted и отсутствие секретов
// в файле журнала FileLogger.
package llm

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// longKey — OpenAI-совместимый ключ длиной 48 символов после «sk-».
func longKey(ch byte) string { return "sk-" + strings.Repeat(string(ch), 48) }

// TestRedactSecrets покрывает все три класса регулярных выражений.
func TestRedactSecrets(t *testing.T) {
	key := longKey('K')

	tests := []struct {
		name     string
		input    string
		contains string // что должно остаться в строке
		absent   string // чего не должно быть (сырой секрет)
	}{
		{
			name:     "API-ключ OpenAI",
			input:    fmt.Sprintf("invalid api key provided: %s for org x", key),
			contains: "sk-***",
			absent:   key,
		},
		{
			name:     "Bearer токен",
			input:    `Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.2f-secret_sig`,
			contains: "Bearer ***",
			absent:   "eyJhbGciOiJIUzI1NiJ9",
		},
		{
			name:     "пароль в URL",
			input:    `Post "https://admin:s3cr3tP4ss@db.internal:5432/health": dial tcp`,
			contains: "://***:***@db.internal:5432",
			absent:   "s3cr3tP4ss",
		},
		{
			name:     "все три класса в одной строке",
			input:    fmt.Sprintf(`GET https://user:%s@api.example.com/v1/chat (Bearer %s) → 401`, longKey('a'), longKey('b')),
			contains: "://***:***@api.example.com",
			absent:   "s3cr3t",
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			got := RedactSecrets(tt.input)
			assert.Contains(t, got, "***")
			if tt.contains != "" {
				assert.Contains(t, got, tt.contains)
			}
			// Сырой секрет исчез; хвосты URL/пути сохранились.
			for _, secret := range []string{key, longKey('a'), longKey('b')} {
				assert.NotContains(t, got, secret)
			}
		})
	}

	// Точные замены по спецификации.
	assert.Equal(t, "sk-***",
		RedactSecrets("key="+longKey('Z'))) // catch-all не трогает уже mask-форму? нет: ключ заменён на sk-***
	assert.Contains(t, RedactSecrets(fmt.Sprintf("hdr Bearer %s end", longKey('Q'))), "Bearer ***")
	assert.Equal(t, "https://***:***@host/path",
		RedactSecrets("https://login:password@host/path"))
}

// TestRedactSecretsKeepsCleanText — чистый текст не искажается.
func TestRedactSecretsKeepsCleanText(t *testing.T) {
	clean := "chat: API вернул пустой список choices (попытка 2 из 3, задержка 1s)"
	assert.Equal(t, clean, RedactSecrets(clean))
}

// TestEventRedacted — все текстовые поля события маскируются,
// цепочка ошибок сохраняется.
func TestEventRedacted(t *testing.T) {
	sentinel := errors.New("сбой API")
	wrapped := fmt.Errorf("chat: ошибка API [invalid_key]: %w (ключ %s, https://u:%s@host)",
		sentinel, longKey('m'), longKey('n'))

	ev := Event{
		Kind:      EventFailed,
		Op:        "chat",
		Model:     "qwen2.5-coder",
		NextModel: "fallback-model",
		Err:       wrapped,
	}
	red := ev.Redacted()

	msg := red.Err.Error()
	assert.NotContains(t, msg, longKey('m'))
	assert.NotContains(t, msg, longKey('n'))
	assert.Contains(t, msg, "sk-***")
	assert.Contains(t, msg, "://***:***@host")

	// Цепочка сохранена: errors.Is проходит сквозь redactedError.
	assert.ErrorIs(t, red.Err, sentinel)

	// Исходное событие не мутировалось (копия).
	assert.Contains(t, ev.Err.Error(), longKey('m'))
}

// TestFileLoggerRedactsSecrets — сквозная проверка: секрет из ошибки
// не попадает на диск в llm.log.
func TestFileLoggerRedactsSecrets(t *testing.T) {
	path := filepath.Join(t.TempDir(), "llm.log")
	l, err := NewFileLogger(path)
	require.NoError(t, err)

	key := longKey('X')
	l.LogEvent(Event{
		Kind:  EventFailed,
		Op:    "chat",
		Model: "qwen2.5-coder",
		Err: fmt.Errorf("POST https://user:%s@api.example.com/v1/chat (Bearer %s): 401 invalid key",
			key, key),
	})
	require.NoError(t, l.Close())

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	content := string(data)

	assert.NotContains(t, content, key, "сырой ключ не попал в журнал")
	assert.Contains(t, content, "sk-***")
	assert.Contains(t, content, "Bearer ***")
	assert.Contains(t, content, "://***:***@api.example.com")
}
