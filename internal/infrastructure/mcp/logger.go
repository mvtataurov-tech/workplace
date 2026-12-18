package mcp

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// DefaultLogPath — журнал обращений ко внешним системам.
const DefaultLogPath = ".workplace/logs/mcp.log"

// FileLogger возвращает функцию, дописывающую строки с временем в файл path
// (каталог создаётся при первой записи). Ошибки записи игнорируются:
// журнал не должен мешать работе. Безопасна для параллельных вызовов.
func FileLogger(path string) func(string) {
	var mu sync.Mutex
	return func(msg string) {
		mu.Lock()
		defer mu.Unlock()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return
		}
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return
		}
		defer f.Close()
		_, _ = fmt.Fprintf(f, "%s %s\n", time.Now().Format(time.RFC3339), msg)
	}
}
