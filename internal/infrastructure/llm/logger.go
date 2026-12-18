package llm

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// DefaultLogPath — журнал запросов к LLM.
const DefaultLogPath = ".workplace/logs/llm.log"

// FileLogger пишет события клиента (ошибки, повторы, смена модели, кэш)
// построчно в файл. Чувствительные данные в тексте событий (API-ключи,
// Bearer-токены, пароли в URL) маскируются перед записью.
type FileLogger struct {
	mu   sync.Mutex
	path string
	f    *os.File // открывается при первой записи
	now  func() time.Time
	skip map[EventKind]bool
}

// NewFileLogger создаёт журнал в path. Файл (и каталог) создаются при первой
// записи: пока ошибок нет, на диске ничего не появляется. Попадания в кэш в
// журнал не пишутся: это не ошибки.
func NewFileLogger(path string) (*FileLogger, error) {
	if path == "" {
		return nil, errors.New("llm: пустой путь журнала")
	}
	return &FileLogger{path: path, now: time.Now, skip: map[EventKind]bool{EventCacheHit: true}}, nil
}

// LogEvent записывает событие.
func (l *FileLogger) LogEvent(e Event) {
	if l == nil || l.skip[e.Kind] {
		return
	}
	// Маскирование секретов перед записью (defense-in-depth: emit клиента
	// уже редоктирует, но журнал могут использовать и другие источники).
	e = e.Redacted()

	level := "WARN"
	if e.Kind == EventFailed {
		level = "ERROR"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s [%s] %s op=%s model=%s", l.now().Format(time.RFC3339), level, e.Kind, e.Op, e.Model)
	if e.MaxAttempts > 0 {
		fmt.Fprintf(&b, " attempt=%d/%d", e.Attempt, e.MaxAttempts)
	}
	if e.Delay > 0 {
		fmt.Fprintf(&b, " delay=%s", e.Delay)
	}
	if e.NextModel != "" {
		fmt.Fprintf(&b, " next_model=%s", e.NextModel)
	}
	if e.Kind == EventTruncate {
		fmt.Fprintf(&b, " tokens=%d", e.Tokens)
	}
	if e.Err != nil {
		// Сначала маскируем (сделано в Redacted), затем обрезаем длину.
		fmt.Fprintf(&b, " err=%q", truncateRunes(e.Err.Error(), maxLogErrRunes))
	}
	b.WriteByte('\n')

	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		if err := os.MkdirAll(filepath.Dir(l.path), 0o755); err != nil {
			return
		}
		f, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return
		}
		l.f = f
	}
	_, _ = l.f.WriteString(b.String())
}

// Close закрывает файл журнала.
func (l *FileLogger) Close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return nil
	}
	err := l.f.Close()
	l.f = nil
	return err
}

// maxLogErrRunes — предел длины текста ошибки в журнале (ответ сервера бывает огромным).
const maxLogErrRunes = 300

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
