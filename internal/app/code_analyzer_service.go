package app

import (
	"errors"
	"fmt"
	"os"
	"sync"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/parser"
)

// ErrMapNotBuilt — карта проекта ещё не построена: сначала нужен вызов
// EnsureMapUpdated.
var ErrMapNotBuilt = errors.New("app: карта проекта не построена")

// CodeAnalyzerService строит и кэширует ProjectMap (карту проекта) в памяти.
//
// Кэш инвалидируется, если с момента последнего сканирования изменился
// отпечаток (mtime + размер) любого исходного файла, добавился/удалился
// файл или сменились директория/список расширений. Парсинг AST всего
// проекта дорогой, а на типичном дереве изменений мало — повторный обход
// почти всегда бесплатный. Отпечаток файлов — тот же fileFingerprint,
// что и у кэша токенов (context_tokens.go).
type CodeAnalyzerService struct {
	mu       sync.Mutex
	analyzer parser.CodeAnalyzer

	dir  string   // директория последнего сканирования
	exts []string // расширения последнего сканирования

	pmap *parser.ProjectMap

	// fingerprints — отпечаток каждого файла на момент последнего сканирования.
	fingerprints map[string]fileFingerprint
}

// NewCodeAnalyzerService создаёт сервис анализа. Пустой анализатор —
// GoAnalyzer по умолчанию.
func NewCodeAnalyzerService(analyzer parser.CodeAnalyzer) *CodeAnalyzerService {
	if analyzer == nil {
		analyzer = parser.NewGoAnalyzer()
	}
	return &CodeAnalyzerService{
		analyzer:     analyzer,
		fingerprints: make(map[string]fileFingerprint),
	}
}

// EnsureMapUpdated строит или обновляет карту проекта для директории dir.
// Если кэш свежий (те же директория, расширения и отпечатки всех файлов) —
// повторный парсинг AST не выполняется.
func (s *CodeAnalyzerService) EnsureMapUpdated(dir string, extensions ...string) error {
	if dir == "" {
		return errors.New("app: EnsureMapUpdated: пуста директория проекта")
	}

	exts := parser.NormalizeExts(extensions)

	// Отпечатки файлов собираются до захвата мьютекса — обход дешёвый
	// (только stat), зато решение «пересканировать или нет» принимается
	// по актуальному состоянию диска.
	fps, err := scanFingerprints(dir, exts)
	if err != nil {
		return fmt.Errorf("app: обновление карты проекта %q: %w", dir, err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	// Кэш свежий: та же директория, расширения и все отпечатки совпадают.
	if s.pmap != nil && s.dir == dir && sameExts(s.exts, exts) && sameFingerprints(s.fingerprints, fps) {
		return nil
	}

	pmap, err := s.analyzer.AnalyzeDir(dir, exts)
	if err != nil {
		return fmt.Errorf("app: анализ директории %q: %w", dir, err)
	}

	s.dir = dir
	s.exts = exts
	s.pmap = pmap
	s.fingerprints = fps
	return nil
}

// GetProjectMap возвращает последнюю построенную карту проекта.
// Требует предварительного вызова EnsureMapUpdated (иначе ErrMapNotBuilt).
func (s *CodeAnalyzerService) GetProjectMap() (*parser.ProjectMap, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pmap == nil {
		return nil, ErrMapNotBuilt
	}
	return s.pmap, nil
}

// FileSummary возвращает краткое описание одного файла через анализатор.
func (s *CodeAnalyzerService) FileSummary(path string) (*parser.FileSummary, error) {
	return s.analyzer.GetFileSummary(path)
}

// scanFingerprints собирает отпечатки (mtime + размер) всех исходных файлов
// директории. Правила обхода те же, что и у анализатора — parser.WalkSourceFiles.
func scanFingerprints(dir string, exts []string) (map[string]fileFingerprint, error) {
	fps := make(map[string]fileFingerprint)
	err := parser.WalkSourceFiles(dir, exts, func(path string) error {
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		fps[path] = fileFingerprint{modTime: info.ModTime(), size: info.Size()}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("обход %q: %w", dir, err)
	}
	return fps, nil
}

// sameFingerprints — совпадают ли наборы «путь → отпечаток».
func sameFingerprints(a, b map[string]fileFingerprint) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		bv, ok := b[k]
		if !ok || bv != v {
			return false
		}
	}
	return true
}

// sameExts — совпадают ли списки расширений (порядок не важен).
func sameExts(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	set := make(map[string]bool, len(a))
	for _, e := range a {
		set[e] = true
	}
	for _, e := range b {
		if !set[e] {
			return false
		}
	}
	return true
}
