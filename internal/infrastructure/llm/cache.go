package llm

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// Значения кэша по умолчанию.
const (
	// DefaultCacheDir — каталог кэша ответов LLM.
	DefaultCacheDir = ".workplace/cache/llm"
	// DefaultProjectConfigPath — YAML-конфиг проекта (секции cache и llm).
	DefaultProjectConfigPath = ".workplace/config.yaml"

	DefaultCacheTTL     = 24 * time.Hour
	DefaultCacheMaxSize = 100 << 20 // 100 MB

	statsFileName = "stats.json" // статистика (hit/miss, токены)
	depsFileName  = "deps.json"  // отпечатки артефактов для инвалидации
)

// CacheConfig — настройки кэша (секция cache в .workplace/config.yaml).
type CacheConfig struct {
	Enabled bool          // кэш включён
	TTL     time.Duration // время жизни записи
	MaxSize int64         // предел размера каталога в байтах
}

// DefaultCacheConfig возвращает настройки по умолчанию: включён, 24 часа, 100 MB.
func DefaultCacheConfig() CacheConfig {
	return CacheConfig{Enabled: true, TTL: DefaultCacheTTL, MaxSize: DefaultCacheMaxSize}
}

// cacheFile — секция cache в YAML.
type cacheFile struct {
	Cache *struct {
		Enabled *bool     `yaml:"enabled"`
		TTL     *Duration `yaml:"ttl"`
		MaxSize *ByteSize `yaml:"max_size"`
	} `yaml:"cache"`
}

// LoadCacheConfig читает секцию cache из YAML-файла:
//
//	cache:
//	  enabled: true
//	  ttl: 24h
//	  max_size: 100MB
//
// Отсутствие файла или секции — не ошибка (значения по умолчанию). При
// некорректных значениях возвращаются значения по умолчанию и ошибка.
func LoadCacheConfig(path string) (CacheConfig, error) {
	cfg := DefaultCacheConfig()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return cfg, fmt.Errorf("llm: чтение конфига %s: %w", path, err)
	}
	var raw cacheFile
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return DefaultCacheConfig(), fmt.Errorf("llm: секция cache в %s: %w", path, err)
	}
	if raw.Cache == nil {
		return cfg, nil
	}
	// Некорректное значение не отменяет остальные: берём всё, что верно,
	// а по неверному оставляем значение по умолчанию и сообщаем об ошибке.
	var errs []error
	if raw.Cache.Enabled != nil {
		cfg.Enabled = *raw.Cache.Enabled
	}
	if raw.Cache.TTL != nil {
		if raw.Cache.TTL.D() <= 0 {
			errs = append(errs, fmt.Errorf("llm: cache.ttl в %s должен быть положительным", path))
		} else {
			cfg.TTL = raw.Cache.TTL.D()
		}
	}
	if raw.Cache.MaxSize != nil {
		if *raw.Cache.MaxSize <= 0 {
			errs = append(errs, fmt.Errorf("llm: cache.max_size в %s должен быть положительным", path))
		} else {
			cfg.MaxSize = int64(*raw.Cache.MaxSize)
		}
	}
	return cfg, errors.Join(errs...)
}

// OpenCache создаёт кэш в dir с настройками из YAML-файла configPath.
// Ошибка конфигурации не фатальна: кэш создаётся с настройками по умолчанию,
// ошибка возвращается для показа пользователю.
func OpenCache(configPath, dir string) (*Cache, error) {
	cfg, err := LoadCacheConfig(configPath)
	c := NewCacheWithConfig(dir, cfg)
	c.PurgeExpired() // просроченное с прошлых запусков не должно занимать диск
	return c, err
}

// CacheKey — всё, от чего зависит ответ модели. Одинаковый ключ — тот же ответ.
type CacheKey struct {
	Messages     []Message `json:"messages"`
	Endpoint     string    `json:"endpoint,omitempty"` // другой сервер — другой ответ
	Model        string    `json:"model,omitempty"`
	SystemPrompt string    `json:"system,omitempty"`
	Temperature  *float32  `json:"temperature,omitempty"`
	MaxTokens    int       `json:"max_tokens,omitempty"`
}

// Hash возвращает SHA-256 ключа в hex (имя файла записи).
func (k CacheKey) Hash() string {
	data, _ := json.Marshal(k) // порядок полей структуры стабилен
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// CacheEntry — запись кэша: файл {hash}.json.
type CacheEntry struct {
	Prompt           []Message `json:"prompt"`
	Response         string    `json:"response"`
	Timestamp        time.Time `json:"timestamp"`
	TokensUsed       int       `json:"tokens_used"`
	Model            string    `json:"model,omitempty"`
	PromptTokens     int       `json:"prompt_tokens,omitempty"`
	CompletionTokens int       `json:"completion_tokens,omitempty"`
	FinishReason     string    `json:"finish_reason,omitempty"`
	// Tags — этапы/артефакты, от которых зависит ответ (см. InvalidateTags).
	Tags []string `json:"tags,omitempty"`
}

// CacheStats — статистика кэша.
type CacheStats struct {
	Hits        int           `json:"hits"`
	Misses      int           `json:"misses"`
	TokensSaved int           `json:"tokens_saved"`
	Entries     int           `json:"-"`
	SizeBytes   int64         `json:"-"`
	Enabled     bool          `json:"-"`
	TTL         time.Duration `json:"-"`
	MaxSize     int64         `json:"-"`
}

// HitRatio — доля попаданий (0..1); без запросов — 0.
func (s CacheStats) HitRatio() float64 {
	if total := s.Hits + s.Misses; total > 0 {
		return float64(s.Hits) / float64(total)
	}
	return 0
}

// String форматирует статистику для чата.
func (s CacheStats) String() string {
	state := "включён"
	if !s.Enabled {
		state = "выключен"
	}
	return fmt.Sprintf("Кэш LLM (%s): попаданий %d, промахов %d (hit ratio %.1f%%), сэкономлено токенов %d; "+
		"записей %d, размер %s из %s, TTL %s",
		state, s.Hits, s.Misses, s.HitRatio()*100, s.TokensSaved,
		s.Entries, FormatBytes(s.SizeBytes), FormatBytes(s.MaxSize), s.TTL)
}

// Cache — файловый кэш ответов LLM. Потокобезопасен.
type Cache struct {
	dir string

	mu      sync.Mutex
	cfg     CacheConfig
	stats   CacheStats // всего: значения на диске + накопленное этим процессом
	pending CacheStats // ещё не записано в stats.json (прирост этого процесса)
	saved   time.Time  // когда статистика последний раз писалась на диск
	size    int64      // оценка размера записей (чтобы не читать каталог при каждой записи)
	sized   bool
	now     func() time.Time
}

// statsFlushInterval — как часто счётчики сбрасываются на диск: не при каждом
// обращении к кэшу. При выходе нужно вызвать Flush (Project.Close делает это).
const statsFlushInterval = 2 * time.Second

// NewCache создаёт кэш в каталоге dir с настройками по умолчанию.
func NewCache(dir string) *Cache { return NewCacheWithConfig(dir, DefaultCacheConfig()) }

// NewCacheWithConfig создаёт кэш с указанными настройками. Статистика
// прошлых запусков подхватывается из stats.json.
func NewCacheWithConfig(dir string, cfg CacheConfig) *Cache {
	if cfg.TTL <= 0 {
		cfg.TTL = DefaultCacheTTL
	}
	if cfg.MaxSize <= 0 {
		cfg.MaxSize = DefaultCacheMaxSize
	}
	c := &Cache{dir: dir, cfg: cfg, now: time.Now}
	if data, err := os.ReadFile(filepath.Join(dir, statsFileName)); err == nil {
		_ = json.Unmarshal(data, &c.stats)
	}
	return c
}

// Dir возвращает каталог кэша.
func (c *Cache) Dir() string { return c.dir }

// Config возвращает текущие настройки.
func (c *Cache) Config() CacheConfig {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cfg
}

// Enabled сообщает, включён ли кэш (nil-кэш считается выключенным).
func (c *Cache) Enabled() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cfg.Enabled
}

// SetEnabled включает или выключает кэш.
func (c *Cache) SetEnabled(on bool) {
	c.mu.Lock()
	c.cfg.Enabled = on
	c.mu.Unlock()
}

// SetClock подменяет источник времени (для проверки TTL в тестах).
func (c *Cache) SetClock(now func() time.Time) {
	c.mu.Lock()
	c.now = now
	c.mu.Unlock()
}

var entryFileRe = regexp.MustCompile(`^[0-9a-f]{64}\.json$`)

func (c *Cache) path(hash string) string { return filepath.Join(c.dir, hash+".json") }

// Get возвращает закэшированный ответ на диалог messages (ключ — только
// сообщения). Для запросов с моделью и параметрами используйте Lookup.
func (c *Cache) Get(messages []Message) (string, bool) {
	e, ok := c.Lookup(CacheKey{Messages: messages})
	if !ok {
		return "", false
	}
	return e.Response, true
}

// Set сохраняет ответ на диалог messages; tokens — потраченные токены
// (столько будет засчитано как сэкономленное при каждом попадании).
func (c *Cache) Set(messages []Message, response string, tokens int) {
	_ = c.Store(CacheKey{Messages: messages}, CacheEntry{Response: response, TokensUsed: tokens})
}

// Lookup ищет запись по ключу. Просроченная запись удаляется и считается
// промахом. Попадание продлевает «возраст использования» файла (LRU при
// вытеснении), но не TTL.
func (c *Cache) Lookup(key CacheKey) (*CacheEntry, bool) {
	if c == nil {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.cfg.Enabled {
		return nil, false
	}

	path := c.path(key.Hash())
	data, err := os.ReadFile(path)
	if err != nil {
		c.missLocked()
		return nil, false
	}
	var e CacheEntry
	if err := json.Unmarshal(data, &e); err != nil || e.Response == "" {
		_ = os.Remove(path) // повреждённая запись
		c.missLocked()
		return nil, false
	}
	if c.now().Sub(e.Timestamp) > c.cfg.TTL {
		_ = os.Remove(path)
		c.missLocked()
		return nil, false
	}

	now := c.now()
	_ = os.Chtimes(path, now, now)
	c.stats.Hits++
	c.stats.TokensSaved += e.TokensUsed
	c.pending.Hits++
	c.pending.TokensSaved += e.TokensUsed
	c.saveStatsLocked(false)
	return &e, true
}

func (c *Cache) missLocked() {
	c.stats.Misses++
	c.pending.Misses++
	c.saveStatsLocked(false)
}

// Store записывает ответ в кэш (атомарно) и вытесняет старые записи, если
// каталог превысил max_size. Пустые ответы не кэшируются.
func (c *Cache) Store(key CacheKey, e CacheEntry) error {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.cfg.Enabled || strings.TrimSpace(e.Response) == "" {
		return nil
	}
	e.Prompt = key.Messages
	if e.Model == "" {
		e.Model = key.Model
	}
	e.Timestamp = c.now()
	if e.TokensUsed == 0 {
		e.TokensUsed = e.PromptTokens + e.CompletionTokens
	}

	data, err := json.MarshalIndent(e, "", "  ")
	if err != nil {
		return err
	}
	if err := writeFileAtomic(c.path(key.Hash()), data); err != nil {
		return fmt.Errorf("llm: запись кэша: %w", err)
	}
	// Порядок вытеснения задают часы кэша (в тестах — подменённые).
	_ = os.Chtimes(c.path(key.Hash()), e.Timestamp, e.Timestamp)
	if c.sized {
		c.size += int64(len(data))
	}
	c.evictLocked()
	return nil
}

// cacheFileInfo — запись каталога кэша.
type cacheFileInfo struct {
	path string
	size int64
	used time.Time
}

func (c *Cache) listLocked() []cacheFileInfo {
	items, err := os.ReadDir(c.dir)
	if err != nil {
		return nil
	}
	var out []cacheFileInfo
	for _, it := range items {
		if it.IsDir() || !entryFileRe.MatchString(it.Name()) {
			continue
		}
		info, err := it.Info()
		if err != nil {
			continue
		}
		out = append(out, cacheFileInfo{filepath.Join(c.dir, it.Name()), info.Size(), info.ModTime()})
	}
	return out
}

// evictLocked укладывает каталог в max_size: сначала удаляются просроченные
// записи, затем самые давно использованные. Каталог читается только когда
// оценка размера превысила лимит.
func (c *Cache) evictLocked() {
	if c.sized && c.size <= c.cfg.MaxSize {
		return
	}
	files := c.listLocked()
	var total int64
	for _, f := range files {
		total += f.size
	}
	c.size, c.sized = total, true
	if total <= c.cfg.MaxSize {
		return
	}

	// Просроченные записи бесполезны — убираем их первыми.
	c.purgeExpiredLocked()
	files = c.listLocked()
	total = 0
	for _, f := range files {
		total += f.size
	}
	sort.Slice(files, func(i, j int) bool { return files[i].used.Before(files[j].used) })
	for _, f := range files {
		if total <= c.cfg.MaxSize {
			break
		}
		if os.Remove(f.path) == nil {
			total -= f.size
		}
	}
	c.size = total
}

// PurgeExpired удаляет записи с истёкшим TTL и возвращает их число.
func (c *Cache) PurgeExpired() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.purgeExpiredLocked()
}

func (c *Cache) purgeExpiredLocked() int {
	now := c.now()
	n, _ := c.removeLocked(func(e *CacheEntry) bool { return now.Sub(e.Timestamp) > c.cfg.TTL })
	c.sized = false
	return n
}

// Clear удаляет все записи кэша (статистика сохраняется) и возвращает
// число удалённых записей. Реализует команду /clear-cache.
func (c *Cache) Clear() (int, error) {
	if c == nil {
		return 0, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sized = false
	return c.removeLocked(func(*CacheEntry) bool { return true })
}

// InvalidateTags удаляет записи, помеченные хотя бы одним из тегов.
func (c *Cache) InvalidateTags(tags ...string) (int, error) {
	if c == nil || len(tags) == 0 {
		return 0, nil
	}
	set := make(map[string]bool, len(tags))
	for _, t := range tags {
		set[t] = true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.removeLocked(func(e *CacheEntry) bool {
		for _, t := range e.Tags {
			if set[t] {
				return true
			}
		}
		return false
	})
}

// removeLocked удаляет записи, для которых match вернул true
// (нечитаемые файлы удаляются всегда).
func (c *Cache) removeLocked(match func(*CacheEntry) bool) (int, error) {
	var errs []error
	removed := 0
	for _, f := range c.listLocked() {
		var e CacheEntry
		data, err := os.ReadFile(f.path)
		if err == nil && json.Unmarshal(data, &e) == nil && !match(&e) {
			continue
		}
		if err := os.Remove(f.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
			continue
		}
		removed++
	}
	return removed, errors.Join(errs...)
}

// SyncDependencies связывает кэш с артефактами. order — теги по порядку
// зависимости (этапы: epic → requirements → … → stories), fingerprints —
// текущий отпечаток артефактов каждого тега. Если отпечаток тега изменился
// с прошлой синхронизации, недействительными становятся записи этого тега
// и всех следующих по цепочке: изменились Requirements — ответы для Story
// устарели. Первое наблюдение тега ничего не инвалидирует. Возвращает
// число удалённых записей и изменившиеся теги.
func (c *Cache) SyncDependencies(order []string, fingerprints map[string]string) (int, []string, error) {
	if c == nil {
		return 0, nil, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	known := map[string]string{}
	if data, err := os.ReadFile(filepath.Join(c.dir, depsFileName)); err == nil {
		_ = json.Unmarshal(data, &known)
	}

	first := -1
	var changed []string
	for i, tag := range order {
		cur, ok := fingerprints[tag]
		if !ok {
			continue
		}
		if prev, seen := known[tag]; seen && prev != cur {
			changed = append(changed, tag)
			if first < 0 {
				first = i
			}
		}
		known[tag] = cur
	}

	removed := 0
	var err error
	if first >= 0 {
		stale := map[string]bool{}
		for _, t := range order[first:] {
			stale[t] = true
		}
		removed, err = c.removeLocked(func(e *CacheEntry) bool {
			for _, t := range e.Tags {
				if stale[t] {
					return true
				}
			}
			return false
		})
	}

	if data, mErr := json.Marshal(known); mErr == nil {
		if wErr := writeFileAtomic(filepath.Join(c.dir, depsFileName), data); wErr != nil && err == nil {
			err = wErr
		}
	}
	return removed, changed, err
}

// Stats возвращает статистику: счётчики за всё время и текущее содержимое.
func (c *Cache) Stats() CacheStats {
	if c == nil {
		return CacheStats{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.stats
	for _, f := range c.listLocked() {
		s.Entries++
		s.SizeBytes += f.size
	}
	s.Enabled, s.TTL, s.MaxSize = c.cfg.Enabled, c.cfg.TTL, c.cfg.MaxSize
	return s
}

// ResetStats обнуляет счётчики попаданий, промахов и сэкономленных токенов.
func (c *Cache) ResetStats() {
	c.mu.Lock()
	c.stats, c.pending = CacheStats{}, CacheStats{}
	c.writeStatsLocked(CacheStats{})
	c.mu.Unlock()
}

// Flush немедленно записывает накопленную статистику на диск.
func (c *Cache) Flush() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.saveStatsLocked(true)
	c.mu.Unlock()
}

// saveStatsLocked сбрасывает прирост счётчиков на диск (раз в
// statsFlushInterval или принудительно). К значениям на диске прирост
// прибавляется, а не затирает их: так счётчики не теряются, когда рядом
// работает другой процесс (TUI и веб).
func (c *Cache) saveStatsLocked(force bool) {
	if c.pending == (CacheStats{}) {
		return
	}
	now := c.now()
	if !force && now.Sub(c.saved) < statsFlushInterval {
		return
	}
	disk := CacheStats{}
	if data, err := os.ReadFile(filepath.Join(c.dir, statsFileName)); err == nil {
		_ = json.Unmarshal(data, &disk)
	}
	disk.Hits += c.pending.Hits
	disk.Misses += c.pending.Misses
	disk.TokensSaved += c.pending.TokensSaved
	c.writeStatsLocked(disk)
	c.stats, c.pending, c.saved = disk, CacheStats{}, now
}

func (c *Cache) writeStatsLocked(s CacheStats) {
	if data, err := json.Marshal(s); err == nil {
		_ = writeFileAtomic(filepath.Join(c.dir, statsFileName), data)
	}
}

// writeFileAtomic пишет файл через временный файл и переименование;
// каталог создаётся при необходимости. Права 0600: в кэше диалоги.
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// EstimateTokens грубо оценивает число токенов текста (≈ 1 токен на 3 руны:
// с запасом для кириллицы).
func EstimateTokens(s string) int {
	return (utf8.RuneCountInString(s) + 2) / 3
}

// EstimateMessagesTokens оценивает число токенов диалога.
func EstimateMessagesTokens(msgs []Message) int {
	n := 0
	for _, m := range msgs {
		n += EstimateTokens(m.Content) + 4 // служебные токены роли
	}
	return n
}
