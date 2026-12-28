// Rate limiting API: фиксированное окно на сессию (по умолчанию
// 100 запросов в минуту). Простой счётчик вместо token bucket достаточен
// для локального инструмента и не аллоцирует фоновые горутины.
package web

import (
	"sync"
	"time"
)

type rateBucket struct {
	count int
	reset time.Time
}

// rateLimiter — счётчики запросов по ключу (ID сессии).
type rateLimiter struct {
	mu      sync.Mutex
	limit   int
	window  time.Duration
	buckets map[string]*rateBucket
}

func newRateLimiter(limit int, window time.Duration) *rateLimiter {
	if limit <= 0 {
		limit = 100
	}
	if window <= 0 {
		window = time.Minute
	}
	return &rateLimiter{limit: limit, window: window, buckets: map[string]*rateBucket{}}
}

// Allow учитывает запрос по ключу и сообщает, укладывается ли он в лимит.
func (l *rateLimiter) Allow(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	b, ok := l.buckets[key]
	if !ok || !now.Before(b.reset) {
		b = &rateBucket{count: 0, reset: now.Add(l.window)}
		l.buckets[key] = b
	}
	b.count++
	return b.count <= l.limit
}

// Reset очищает все счётчики (используется в тестах).
func (l *rateLimiter) Reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.buckets = map[string]*rateBucket{}
}
