// Package ttlcache — минималистичный потокобезопасный кэш с TTL.
// Используется для кэша состояний pull request'ов (git) и списка моделей
// (llm): значения дешёвые, инвалидация — по времени жизни.
package ttlcache

import (
	"sync"
	"time"
)

type entry[V any] struct {
	value   V
	expires time.Time
}

// Cache — generic-кэш с временем жизни записей. Нулевой TTL означает
// «никогда не истекать».
type Cache[V any] struct {
	mu    sync.RWMutex
	ttl   time.Duration
	now   func() time.Time
	items map[string]entry[V]
}

// New создаёт кэш с указанным TTL.
func New[V any](ttl time.Duration) *Cache[V] {
	return &Cache[V]{ttl: ttl, now: time.Now, items: map[string]entry[V]{}}
}

// SetClock подменяет источник времени (для тестов).
func (c *Cache[V]) SetClock(now func() time.Time) {
	c.mu.Lock()
	c.now = now
	c.mu.Unlock()
}

// Get возвращает значение по ключу. Просроченная запись удаляется и
// считается промахом.
func (c *Cache[V]) Get(key string) (V, bool) {
	c.mu.RLock()
	e, ok := c.items[key]
	c.mu.RUnlock()
	if !ok {
		var zero V
		return zero, false
	}
	if c.ttl > 0 && !e.expires.IsZero() && c.now().After(e.expires) {
		c.Delete(key)
		var zero V
		return zero, false
	}
	return e.value, true
}

// Set сохраняет значение (перезаписывая предыдущее).
func (c *Cache[V]) Set(key string, value V) {
	c.mu.Lock()
	var exp time.Time
	if c.ttl > 0 {
		exp = c.now().Add(c.ttl)
	}
	c.items[key] = entry[V]{value: value, expires: exp}
	c.mu.Unlock()
}

// Delete удаляет запись.
func (c *Cache[V]) Delete(key string) {
	c.mu.Lock()
	delete(c.items, key)
	c.mu.Unlock()
}

// Clear удаляет все записи.
func (c *Cache[V]) Clear() {
	c.mu.Lock()
	clear(c.items)
	c.mu.Unlock()
}

// Len возвращает число записей (включая потенциально просроченные —
// они вычищаются при Get).
func (c *Cache[V]) Len() int {
	c.mu.RLock()
	n := len(c.items)
	c.mu.RUnlock()
	return n
}
