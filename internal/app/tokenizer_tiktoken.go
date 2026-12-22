package app

// Точная токенизация (ROAD-07): TiktokenTokenizer — BPE-подсчёт токенов
// поверх github.com/pkoukk/tiktoken-go (pure Go, без CGO). Заменяет
// консервативную эвристику RuneTokenizer («1 руна ≈ 1 токен»), которая
// завышает оценку для английского текста в ~3–4 раза и обрезает контекст
// слишком агрессивно.
//
// Словарь BPE (cl100k_base / p50k_base) tiktoken-go скачивает при первом
// использовании и кэширует в $TIKTOKEN_CACHE_DIR (по умолчанию
// <tmpdir>/data-gym-cache). Для офлайн-режима подготовьте кэш заранее;
// если словарь недоступен, TokenizerFromEnv откатывается на RuneTokenizer
// с предупреждением — сборка контекста не падает.

import (
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/pkoukk/tiktoken-go"
)

const (
	// TokenEnvVar — переменная окружения выбора токенизатора:
	//   "rune" (по умолчанию) — эвристика «1 руна ≈ 1 токен»;
	//   "cl100k" / "cl100k_base" — GPT-4 / GPT-3.5 / text-embedding-ada-002;
	//   "p50k" / "p50k_base"    — code-davinci-002 и старые модели кода;
	//   любое другое значение — имя кодировки или модели LLM
	//   (например, "gpt-4", "text-davinci-003").
	TokenEnvVar = "WORKPLACE_TOKENIZER"

	// TokenRune — имя эвристического токенизатора по умолчанию.
	TokenRune = "rune"
	// TokenCl100k — кодировка cl100k_base (основная для современных LLM).
	TokenCl100k = "cl100k_base"
	// TokenP50k — кодировка p50k_base.
	TokenP50k = "p50k_base"
)

// TiktokenTokenizer — точный BPE-токенизатор (реализация app.Tokenizer).
//
// Count потокобезопасен: мьютекс сериализует доступ к кодировке tiktoken-go
// (кэш слияний BPE общий на экземпляр). Экземпляр можно создавать по одному
// на ContextBuilder; сами кодировки tiktoken-go кэшируются глобально.
type TiktokenTokenizer struct {
	mu   sync.Mutex
	name string
	enc  *tiktoken.Tiktoken
}

// NewTiktokenTokenizer создаёт токенизатор по имени кодировки
// ("cl100k_base", "p50k_base", псевдонимы "cl100k", "p50k") или имени
// модели LLM ("gpt-4", "text-davinci-003" и т.д.). Пустое имя — cl100k_base.
//
// При первом вызове словарь BPE может скачиваться в кэш tiktoken-go;
// ошибка возвращается, если сеть недоступна и кэш пуст.
func NewTiktokenTokenizer(encodingName string) (*TiktokenTokenizer, error) {
	name := normalizeEncodingName(encodingName)
	if name == "" {
		name = TokenCl100k
	}

	enc, err := tiktoken.GetEncoding(name)
	if err != nil {
		// Не кодировка — пробуем имя модели LLM.
		var modelErr error
		if enc, modelErr = tiktoken.EncodingForModel(name); modelErr != nil {
			return nil, fmt.Errorf("app: токенизатор %q: неизвестная кодировка или модель LLM (%w)", name, err)
		}
	}
	return &TiktokenTokenizer{name: name, enc: enc}, nil
}

// normalizeEncodingName приводит псевдонимы к каноническим именам.
func normalizeEncodingName(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "cl100k", TokenCl100k:
		return TokenCl100k
	case "p50k", TokenP50k:
		return TokenP50k
	}
	return strings.TrimSpace(s)
}

// Count возвращает точное число BPE-токенов текста.
func (t *TiktokenTokenizer) Count(text string) int {
	if text == "" {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.enc.Encode(text, nil, nil))
}

// Name возвращает имя кодировки/модели токенизатора (для логов и метрик).
func (t *TiktokenTokenizer) Name() string { return t.name }

// NewDefaultTokenizer выбирает токенизатор по имени:
// "" или "rune" → RuneTokenizer (эвристика, прежнее поведение);
// иначе — TiktokenTokenizer (кодировка или модель LLM).
func NewDefaultTokenizer(name string) (Tokenizer, error) {
	if n := strings.ToLower(strings.TrimSpace(name)); n == "" || n == TokenRune {
		return RuneTokenizer{}, nil
	}
	return NewTiktokenTokenizer(name)
}

// TokenizerFromEnv выбирает токенизатор по переменной окружения
// WORKPLACE_TOKENIZER (см. TokenEnvVar). При ошибке инициализации точного
// токенизатора (офлайн, неизвестное имя) возвращается RuneTokenizer и
// текст предупреждения — вызывающий код показывает его в TUI/логах.
// Пустое предупреждение — всё встало как задумано.
func TokenizerFromEnv() (tk Tokenizer, warn string) {
	name := os.Getenv(TokenEnvVar)
	tk, err := NewDefaultTokenizer(name)
	if err != nil {
		return RuneTokenizer{}, fmt.Sprintf(
			"app: %s=%q: точный токенизатор недоступен (%v); "+
				"используется эвристика «1 руна ≈ 1 токен» (словарь BPE скачивается при первом запуске — "+
				"задайте TIKTOKEN_CACHE_DIR для офлайн-режима)", TokenEnvVar, name, err)
	}
	return tk, ""
}
