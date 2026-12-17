package llm

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var helloPrompt = []Message{{Role: "user", Content: "Hello"}}

func TestCacheHit(t *testing.T) {
	cache := NewCache(t.TempDir())

	cache.Set(helloPrompt, "Hi there!", 10)

	response, hit := cache.Get(helloPrompt)
	assert.True(t, hit)
	assert.Equal(t, "Hi there!", response)
}

func TestCacheMiss(t *testing.T) {
	cache := NewCache(t.TempDir())
	cache.Set(helloPrompt, "Hi there!", 10)

	_, hit := cache.Get([]Message{{Role: "user", Content: "Другой вопрос"}})
	assert.False(t, hit)
}

// TestCacheInvalidation — TTL: вместо ожидания 25 часов подменяются часы кэша.
func TestCacheInvalidation(t *testing.T) {
	cache := NewCache(t.TempDir())
	now := time.Now()
	cache.SetClock(func() time.Time { return now })

	cache.Set(helloPrompt, "Hi there!", 10)

	now = now.Add(23 * time.Hour) // TTL по умолчанию — 24 часа
	_, hit := cache.Get(helloPrompt)
	assert.True(t, hit, "до истечения TTL запись жива")

	now = now.Add(2 * time.Hour) // 25 часов
	_, hit = cache.Get(helloPrompt)
	assert.False(t, hit, "после TTL запись недействительна")

	// Просроченный файл удалён с диска.
	assert.Zero(t, cache.Stats().Entries)
}

func TestCacheCustomTTL(t *testing.T) {
	cache := NewCacheWithConfig(t.TempDir(), CacheConfig{Enabled: true, TTL: time.Minute, MaxSize: 1 << 20})
	now := time.Now()
	cache.SetClock(func() time.Time { return now })
	cache.Set(helloPrompt, "x", 1)
	now = now.Add(2 * time.Minute)
	_, hit := cache.Get(helloPrompt)
	assert.False(t, hit)
}

func TestCacheFileFormat(t *testing.T) {
	dir := t.TempDir()
	cache := NewCache(dir)
	key := CacheKey{Messages: helloPrompt}
	cache.Set(helloPrompt, "Hi there!", 10)

	data, err := os.ReadFile(filepath.Join(dir, key.Hash()+".json"))
	require.NoError(t, err, "файл называется {hash}.json")

	var raw map[string]any
	require.NoError(t, json.Unmarshal(data, &raw))
	for _, field := range []string{"prompt", "response", "timestamp", "tokens_used"} {
		assert.Contains(t, raw, field)
	}
	assert.Equal(t, "Hi there!", raw["response"])
	assert.EqualValues(t, 10, raw["tokens_used"])
	assert.Len(t, key.Hash(), 64)
}

func TestCacheKeyDependsOnParameters(t *testing.T) {
	temp := float32(0.2)
	base := CacheKey{Messages: helloPrompt, Model: "a"}
	assert.Equal(t, base.Hash(), CacheKey{Messages: helloPrompt, Model: "a"}.Hash())
	assert.NotEqual(t, base.Hash(), CacheKey{Messages: helloPrompt, Model: "b"}.Hash())
	assert.NotEqual(t, base.Hash(), CacheKey{Messages: helloPrompt, Model: "a", Temperature: &temp}.Hash())
	assert.NotEqual(t, base.Hash(), CacheKey{Messages: helloPrompt, Model: "a", SystemPrompt: "s"}.Hash())
	assert.NotEqual(t, base.Hash(), CacheKey{Messages: helloPrompt, Model: "a", MaxTokens: 5}.Hash())
}

func TestCacheStats(t *testing.T) {
	dir := t.TempDir()
	cache := NewCache(dir)
	cache.Set(helloPrompt, "Hi", 10)

	cache.Get(helloPrompt)                                      // hit: +10
	cache.Get(helloPrompt)                                      // hit: +10
	cache.Get([]Message{{Role: "user", Content: "нет такого"}}) // miss

	s := cache.Stats()
	assert.Equal(t, 2, s.Hits)
	assert.Equal(t, 1, s.Misses)
	assert.Equal(t, 20, s.TokensSaved)
	assert.InDelta(t, 2.0/3.0, s.HitRatio(), 0.001)
	assert.Equal(t, 1, s.Entries)
	assert.Positive(t, s.SizeBytes)
	assert.Contains(t, s.String(), "сэкономлено токенов 20")
	assert.Contains(t, s.String(), "66.7%")

	// Счётчики переживают перезапуск (на диск они сбрасываются не при
	// каждом обращении, а по Flush или раз в несколько секунд).
	cache.Flush()
	again := NewCache(dir).Stats()
	assert.Equal(t, 2, again.Hits)
	assert.Equal(t, 20, again.TokensSaved)

	cache.ResetStats()
	assert.Zero(t, cache.Stats().Hits)
}

func TestCacheClear(t *testing.T) {
	cache := NewCache(t.TempDir())
	cache.Set(helloPrompt, "a", 1)
	cache.Set([]Message{{Role: "user", Content: "second"}}, "b", 1)
	cache.Get(helloPrompt)

	removed, err := cache.Clear()
	require.NoError(t, err)
	assert.Equal(t, 2, removed)
	assert.Zero(t, cache.Stats().Entries)
	_, hit := cache.Get(helloPrompt)
	assert.False(t, hit)
	assert.Equal(t, 1, cache.Stats().Hits, "статистика сохраняется")
}

func TestCacheInvalidateTags(t *testing.T) {
	cache := NewCache(t.TempDir())
	require.NoError(t, cache.Store(CacheKey{Messages: helloPrompt}, CacheEntry{Response: "a", Tags: []string{"stories"}}))
	other := []Message{{Role: "user", Content: "x"}}
	require.NoError(t, cache.Store(CacheKey{Messages: other}, CacheEntry{Response: "b", Tags: []string{"epic"}}))

	n, err := cache.InvalidateTags("stories")
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	_, hit := cache.Get(helloPrompt)
	assert.False(t, hit)
	_, hit = cache.Get(other)
	assert.True(t, hit)
}

// Изменились Requirements — кэш для Story недействителен, а для Epic остаётся.
func TestCacheSyncDependencies(t *testing.T) {
	cache := NewCache(t.TempDir())
	order := []string{"epic", "requirements", "stories"}
	put := func(content, tag string) []Message {
		msgs := []Message{{Role: "user", Content: content}}
		require.NoError(t, cache.Store(CacheKey{Messages: msgs}, CacheEntry{Response: "ответ " + content, Tags: []string{tag}}))
		return msgs
	}
	has := func(m []Message) bool { _, ok := cache.Get(m); return ok }

	// Первое наблюдение ничего не инвалидирует.
	n, changed, err := cache.SyncDependencies(order, map[string]string{"epic": "e1", "requirements": "r1", "stories": "s1"})
	require.NoError(t, err)
	assert.Zero(t, n)
	assert.Empty(t, changed)

	epic, reqs, story := put("e", "epic"), put("r", "requirements"), put("s", "stories")

	// Без изменений — всё на месте.
	n, _, err = cache.SyncDependencies(order, map[string]string{"epic": "e1", "requirements": "r1", "stories": "s1"})
	require.NoError(t, err)
	assert.Zero(t, n)

	// Requirements изменились: инвалидируются requirements и stories.
	n, changed, err = cache.SyncDependencies(order, map[string]string{"epic": "e1", "requirements": "r2", "stories": "s1"})
	require.NoError(t, err)
	assert.Equal(t, 2, n)
	assert.Equal(t, []string{"requirements"}, changed)
	assert.True(t, has(epic))
	assert.False(t, has(reqs))
	assert.False(t, has(story))

	// Повторная синхронизация с теми же отпечатками — тишина.
	n, _, _ = cache.SyncDependencies(order, map[string]string{"epic": "e1", "requirements": "r2", "stories": "s1"})
	assert.Zero(t, n)
}

func TestCacheEvictionByMaxSize(t *testing.T) {
	cache := NewCacheWithConfig(t.TempDir(), CacheConfig{Enabled: true, TTL: time.Hour, MaxSize: 3000})
	now := time.Now()
	cache.SetClock(func() time.Time { return now }) // порядок вытеснения задают часы, а не файловая система

	big := strings.Repeat("a", 900)
	var prompts [][]Message
	for i := 0; i < 6; i++ {
		msgs := []Message{{Role: "user", Content: string(rune('a' + i))}}
		prompts = append(prompts, msgs)
		require.NoError(t, cache.Store(CacheKey{Messages: msgs}, CacheEntry{Response: big}))
		now = now.Add(time.Minute)
	}

	s := cache.Stats()
	assert.LessOrEqual(t, s.SizeBytes, int64(3000))
	assert.Less(t, s.Entries, 6)
	_, hit := cache.Get(prompts[5])
	assert.True(t, hit, "свежая запись сохранена")
	_, hit = cache.Get(prompts[0])
	assert.False(t, hit, "самая старая вытеснена")
}

func TestCacheDisabled(t *testing.T) {
	dir := t.TempDir()
	cache := NewCacheWithConfig(dir, CacheConfig{Enabled: false, TTL: time.Hour, MaxSize: 1 << 20})
	cache.Set(helloPrompt, "x", 1)
	_, hit := cache.Get(helloPrompt)
	assert.False(t, hit)
	assert.Zero(t, cache.Stats().Misses, "выключенный кэш статистику не ведёт")
	assert.False(t, cache.Enabled())

	var nilCache *Cache
	assert.False(t, nilCache.Enabled())
	_, hit = nilCache.Lookup(CacheKey{})
	assert.False(t, hit)
}

func TestCacheCorruptEntry(t *testing.T) {
	dir := t.TempDir()
	cache := NewCache(dir)
	path := filepath.Join(dir, CacheKey{Messages: helloPrompt}.Hash()+".json")
	require.NoError(t, os.WriteFile(path, []byte("{не json"), 0o600))

	_, hit := cache.Get(helloPrompt)
	assert.False(t, hit)
	_, err := os.Stat(path)
	assert.True(t, os.IsNotExist(err), "повреждённая запись удалена")
}

func TestCacheDoesNotStoreEmptyResponse(t *testing.T) {
	cache := NewCache(t.TempDir())
	cache.Set(helloPrompt, "   ", 1)
	assert.Zero(t, cache.Stats().Entries)
}

func writeYAML(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(p, []byte(content), 0o644))
	return p
}

func TestLoadCacheConfig(t *testing.T) {
	cfg, err := LoadCacheConfig(writeYAML(t, "theme: dark\ncache:\n  enabled: false\n  ttl: 2h\n  max_size: 50MB\n"))
	require.NoError(t, err)
	assert.Equal(t, CacheConfig{Enabled: false, TTL: 2 * time.Hour, MaxSize: 50 << 20}, cfg)

	cfg, err = LoadCacheConfig(writeYAML(t, "cache:\n  ttl: 7d\n  max_size: 1.5GB\n"))
	require.NoError(t, err)
	assert.True(t, cfg.Enabled, "enabled по умолчанию true")
	assert.Equal(t, 7*24*time.Hour, cfg.TTL)
	assert.EqualValues(t, int64(1.5*(1<<30)), cfg.MaxSize)
}

func TestLoadCacheConfigDefaultsAndErrors(t *testing.T) {
	cfg, err := LoadCacheConfig(filepath.Join(t.TempDir(), "нет.yaml"))
	require.NoError(t, err)
	assert.Equal(t, DefaultCacheConfig(), cfg)
	assert.Equal(t, 24*time.Hour, cfg.TTL)
	assert.EqualValues(t, 100<<20, cfg.MaxSize)

	cfg, err = LoadCacheConfig(writeYAML(t, "theme: dark\n"))
	require.NoError(t, err)
	assert.Equal(t, DefaultCacheConfig(), cfg)

	for _, bad := range []string{
		"cache:\n  ttl: быстро\n", "cache:\n  ttl: 0s\n", "cache:\n  max_size: много\n", "cache:\n  max_size: 0\n", "cache: [\n",
	} {
		cfg, err = LoadCacheConfig(writeYAML(t, bad))
		require.Error(t, err, bad)
		assert.Equal(t, DefaultCacheConfig(), cfg, "при ошибке — значения по умолчанию")
	}
}

func TestParseUnits(t *testing.T) {
	d, err := ParseDuration("1d12h")
	require.NoError(t, err)
	assert.Equal(t, 36*time.Hour, d)
	_, err = ParseDuration("")
	assert.Error(t, err)

	for in, want := range map[string]int64{"100MB": 100 << 20, "512k": 512 << 10, "2gb": 2 << 30, "1024": 1024, "10 MB": 10 << 20} {
		got, err := ParseByteSize(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, got, in)
	}
	_, err = ParseByteSize("-5MB")
	assert.Error(t, err)
	assert.Equal(t, "1.5 MB", FormatBytes(3<<19))
	assert.Equal(t, "512 B", FormatBytes(512))
}

func TestOpenCache(t *testing.T) {
	cache, err := OpenCache(writeYAML(t, "cache:\n  ttl: 1h\n"), t.TempDir())
	require.NoError(t, err)
	assert.Equal(t, time.Hour, cache.Config().TTL)

	cache, err = OpenCache(writeYAML(t, "cache:\n  ttl: нет\n"), t.TempDir())
	require.Error(t, err)
	assert.Equal(t, DefaultCacheTTL, cache.Config().TTL)
}

func TestCacheConfigKeepsValidFieldsOnError(t *testing.T) {
	cfg, err := LoadCacheConfig(writeYAML(t, "cache:\n  enabled: false\n  ttl: -1h\n  max_size: 5MB\n"))
	require.Error(t, err)
	assert.False(t, cfg.Enabled, "явное отключение кэша не должно теряться из-за ошибки в соседнем поле")
	assert.Equal(t, DefaultCacheTTL, cfg.TTL)
	assert.EqualValues(t, 5<<20, cfg.MaxSize)
}

func TestCachePurgeExpired(t *testing.T) {
	dir := t.TempDir()
	cache := NewCacheWithConfig(dir, CacheConfig{Enabled: true, TTL: time.Hour, MaxSize: 1 << 20})
	now := time.Now()
	cache.SetClock(func() time.Time { return now })
	cache.Set(helloPrompt, "старый", 1)
	now = now.Add(30 * time.Minute)
	cache.Set([]Message{{Role: "user", Content: "новый"}}, "свежий", 1)
	now = now.Add(45 * time.Minute) // первый старше часа, второй — нет

	assert.Equal(t, 1, cache.PurgeExpired())
	assert.Equal(t, 1, cache.Stats().Entries)
}

func TestCacheEvictionDropsExpiredFirst(t *testing.T) {
	cache := NewCacheWithConfig(t.TempDir(), CacheConfig{Enabled: true, TTL: time.Hour, MaxSize: 2500})
	now := time.Now()
	cache.SetClock(func() time.Time { return now })
	big := strings.Repeat("б", 400) // ≈ 1 КБ с JSON

	old := []Message{{Role: "user", Content: "old"}}
	require.NoError(t, cache.Store(CacheKey{Messages: old}, CacheEntry{Response: big}))
	now = now.Add(10 * time.Minute)
	fresh := []Message{{Role: "user", Content: "fresh"}}
	require.NoError(t, cache.Store(CacheKey{Messages: fresh}, CacheEntry{Response: big}))
	now = now.Add(10 * time.Minute)
	_, hit := cache.Get(old) // «старая» использована позже «свежей»: по LRU пережила бы её
	require.True(t, hit)
	now = now.Add(45 * time.Minute) // «старая» теперь просрочена (>1h), «свежая» — нет
	other := []Message{{Role: "user", Content: "other"}}
	require.NoError(t, cache.Store(CacheKey{Messages: other}, CacheEntry{Response: big}))

	_, hit = cache.Get(fresh)
	assert.True(t, hit, "вытеснены просроченные, а не самые давние")
	_, hit = cache.Get(other)
	assert.True(t, hit)
}

func TestCacheStatsMergeAcrossProcesses(t *testing.T) {
	dir := t.TempDir()
	a, b := NewCache(dir), NewCache(dir)
	a.Set(helloPrompt, "x", 5)
	a.Get(helloPrompt)
	b.Get(helloPrompt)
	a.Flush()
	b.Flush()
	assert.Equal(t, 2, NewCache(dir).Stats().Hits, "счётчики двух процессов складываются, а не затирают друг друга")
}

func TestCacheKeyIncludesEndpoint(t *testing.T) {
	a := CacheKey{Messages: helloPrompt, Model: "m", Endpoint: "http://a/v1"}
	b := CacheKey{Messages: helloPrompt, Model: "m", Endpoint: "http://b/v1"}
	assert.NotEqual(t, a.Hash(), b.Hash())
}
