package app

import (
	"fmt"
	"os"
	"sync"
	"time"
	"unicode/utf8"
)

// Tokenizer — подсчёт токенов текста. Реализация подменяется на
// настоящий токенизатор модели; по умолчанию — RuneTokenizer.
type Tokenizer interface {
	// Count возвращает число токенов в тексте (≥ 0).
	Count(text string) int
}

// RuneTokenizer — консервативная эвристика: одна руна ≈ один токен.
// Завышает оценку для английского текста, поэтому безопасна для лимитов.
type RuneTokenizer struct{}

// Count возвращает число рун.
func (RuneTokenizer) Count(text string) int { return utf8.RuneCountInString(text) }

// fileFingerprint — признак неизменности файла для кэша.
type fileFingerprint struct {
	modTime time.Time
	size    int64
}

// fileTokenCache — кэш числа токенов файлов. Запись действительна, пока
// совпадают время изменения и размер файла; при изменении файла запись
// пересчитывается автоматически (инвалидация по отпечатку).
type fileTokenCache struct {
	mu      sync.Mutex
	entries map[string]cachedTokens
	hits    int
	misses  int
}

type cachedTokens struct {
	fp     fileFingerprint
	tokens int
}

func newFileTokenCache() *fileTokenCache {
	return &fileTokenCache{entries: make(map[string]cachedTokens)}
}

// count возвращает число токенов файла и (если считали заново) его
// содержимое. На попадании в кэш файл не читается: content == "",
// loaded == false.
func (c *fileTokenCache) count(path string, tk Tokenizer) (tokens int, content string, loaded bool, err error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, "", false, err
	}
	fp := fileFingerprint{modTime: info.ModTime(), size: info.Size()}

	c.mu.Lock()
	if e, ok := c.entries[path]; ok && e.fp == fp {
		c.hits++
		c.mu.Unlock()
		return e.tokens, "", false, nil
	}
	c.mu.Unlock()

	data, err := os.ReadFile(path)
	if err != nil {
		return 0, "", false, fmt.Errorf("чтение %q: %w", path, err)
	}
	content = string(data)
	tokens = tk.Count(content)

	c.mu.Lock()
	c.entries[path] = cachedTokens{fp: fp, tokens: tokens}
	c.misses++
	c.mu.Unlock()
	return tokens, content, true, nil
}

func (c *fileTokenCache) stats() (hits, misses int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hits, c.misses
}

func (c *fileTokenCache) invalidate(path string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if path == "" {
		c.entries = make(map[string]cachedTokens)
		return
	}
	delete(c.entries, path)
}
