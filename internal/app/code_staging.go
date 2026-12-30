// Двухэтапная генерация кода (панель Review): GenerateAndStage пишет
// файлы из ответа LLM во временную staging-зону (.workplace/staging/)
// и помечает их pending-набором в памяти — без немедленного коммита.
// Пользователь проверяет и правит файлы в веб-панели Review (Monaco),
// а CommitPending применяет утверждённые файлы в основной репозиторий
// (outputDir) и выполняет git-коммит.
//
// Логика ContextBuilder и StageManager не затрагивается: staging — это
// отдельный каталог и отдельный pending-набор внутри CodeGenerator.
package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// DefaultStagingDir — staging-директория по умолчанию (внутри outputDir).
const DefaultStagingDir = ".workplace/staging"

// ErrNoPending — pending-набор пуст: нечего применять/отбрасывать,
// сначала нужна GenerateAndStage.
var ErrNoPending = errors.New("app: нет pending-файлов: сначала выполните GenerateAndStage")

// ErrStagedFileNotFound — файла нет в staging-зоне pending-набора.
var ErrStagedFileNotFound = errors.New("app: файл не найден в staging-зоне")

// StagedFile — файл staging-зоны с содержимым (для REST-панели Review).
type StagedFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// PendingSet — метаданные pending-генерации: история, файлы и момент
// создания. Копия наружу (Pending) — внутренним полем владеет генератор.
type PendingSet struct {
	StoryID   string    `json:"story_id"`
	Files     []string  `json:"files"`
	CreatedAt time.Time `json:"created_at"`
}

// GeneratedCommitMessage — сообщение git-коммита сгенерированного кода
// (общее для одноэтапного GenerateCode и CommitPending).
func GeneratedCommitMessage(storyID string) string {
	return fmt.Sprintf("feat(%s): generated code", storyID)
}

// stagingRoot — действующая staging-директория: заданная через
// SetStagingDir либо DefaultStagingDir внутри outputDir.
func (g *CodeGenerator) stagingRoot() string {
	if g.stagingDir != "" {
		return g.stagingDir
	}
	return filepath.Join(g.outputDir, DefaultStagingDir)
}

// Pending возвращает копию pending-набора (nil — staging пуст).
func (g *CodeGenerator) Pending() *PendingSet {
	g.pendingMu.Lock()
	defer g.pendingMu.Unlock()
	if g.pending == nil {
		return nil
	}
	cp := *g.pending
	cp.Files = append([]string(nil), g.pending.Files...)
	return &cp
}

// GenerateAndStage — первый этап генерации: контекст → LLM → парсинг
// code blocks → запись файлов в staging-зону → форматтеры и линтеры.
// Git-коммита НЕТ: файлы остаются pending, пока пользователь не проверит
// их в панели Review и не вызовет CommitPending.
//
// Повторный вызов заменяет предыдущий pending-набор: старая staging-
// директория удаляется (утверждать можно только последний набор).
func (g *CodeGenerator) GenerateAndStage(storyID string) ([]StagedFile, error) {
	g.report = ValidationReport{Language: g.config.Language}

	files, err := g.generateFiles(storyID)
	if err != nil {
		return nil, err
	}

	root := g.stagingRoot()

	// Предыдущий pending-набор замещается этим — чистим старую staging.
	g.pendingMu.Lock()
	hadPending := g.pending != nil
	g.pendingMu.Unlock()
	if hadPending {
		if err := os.RemoveAll(root); err != nil {
			return nil, fmt.Errorf("app: очистка staging-зоны %q: %w", root, err)
		}
	}

	paths, err := writeGeneratedFiles(root, files)
	if err != nil {
		return nil, err
	}

	g.runValidation(root, paths)

	g.pendingMu.Lock()
	g.pending = &PendingSet{StoryID: storyID, Files: paths, CreatedAt: time.Now()}
	g.pendingMu.Unlock()

	return g.StagedFiles()
}

// StagedFiles возвращает pending-файлы и их содержимое (пустой срез,
// если staging пуст). Ошибка чтения файла — ошибка запроса.
func (g *CodeGenerator) StagedFiles() ([]StagedFile, error) {
	p := g.Pending()
	if p == nil {
		return nil, nil
	}
	root := g.stagingRoot()
	out := make([]StagedFile, 0, len(p.Files))
	for _, rel := range p.Files {
		path, err := safeJoin(root, rel)
		if err != nil {
			return nil, err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("app: чтение staging-файла %q: %w", rel, err)
		}
		out = append(out, StagedFile{Path: rel, Content: string(data)})
	}
	return out, nil
}

// UpdateStagedFile записывает правку пользователя в файл staging-зоны.
// Допустимы только файлы текущего pending-набора (иначе через PUT можно
// было бы писать произвольные файлы в обход генерации); путь защищён
// safeJoin — level'ы те же, что при записи ответа LLM.
func (g *CodeGenerator) UpdateStagedFile(path, content string) error {
	if g.Pending() == nil {
		return ErrNoPending
	}

	// safeJoin — защита от path traversal (абсолютные пути, «..», symlink).
	path, err := safeJoin(g.stagingRoot(), path)
	if err != nil {
		return err
	}

	// Membership-проверка: файл обязан входить в pending-набор.
	// safeJoin может вернуть абсолютный путь (после разрешения symlink),
	// поэтому извлекаем относительный от корня staging-зоны.
	p := g.Pending()
	root := g.stagingRoot()
	rel, relErr := filepath.Rel(root, path)
	if relErr != nil {
		rel = path
	}
	rel = normalizeRelPath(rel)
	found := false
	for _, f := range p.Files {
		if normalizeRelPath(f) == rel {
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("app: файл %q не найден в staging-зоне: %w", path, ErrStagedFileNotFound)
	}

	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		return fmt.Errorf("app: запись staging-файла %q: %w", path, err)
	}
	return nil
}

// CommitPending — второй этап: утверждённые файлы копируются из
// staging-зоны в проект (outputDir) и фиксируются git-коммитом.
//
// При успехе pending-набор очищается, а staging-директория удаляется.
// При сбое git (включая ошибки записи) набор остаётся pending — можно
// повторить коммит или отбросить набор (DiscardPending). «Нечего
// коммитить» (ErrNothingToCommit) — не ошибка: файлы уже зафиксированы.
//
// Возвращает относительные пути закоммиченных файлов.
func (g *CodeGenerator) CommitPending() ([]string, error) {
	p := g.Pending()
	if p == nil {
		return nil, ErrNoPending
	}

	rels := make([]string, 0, len(p.Files))
	for _, f := range p.Files {
		src, err := safeJoin(g.stagingRoot(), f)
		if err != nil {
			return nil, err
		}
		data, err := os.ReadFile(src)
		if err != nil {
			return nil, fmt.Errorf("app: чтение staging-файла %q: %w", f, err)
		}

		dst, err := safeJoin(g.outputDir, f)
		if err != nil {
			return nil, err
		}
		if dir := filepath.Dir(dst); dir != "." && dir != "" {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, fmt.Errorf("app: создание директории %q: %w", dir, err)
			}
		}
		if err := os.WriteFile(dst, data, 0o644); err != nil {
			return nil, fmt.Errorf("app: запись файла %q: %w", dst, err)
		}
		rels = append(rels, normalizeRelPath(f))
	}

	if err := g.commitGenerated(p.StoryID, rels); err != nil {
		return nil, err
	}

	g.pendingMu.Lock()
	g.pending = nil
	g.pendingMu.Unlock()
	_ = os.RemoveAll(g.stagingRoot())

	return rels, nil
}

// DiscardPending отбрасывает pending-набор: staging-директория удаляется,
// файлы в проект не переносятся. Коммита нет.
func (g *CodeGenerator) DiscardPending() error {
	if g.Pending() == nil {
		return ErrNoPending
	}
	if err := os.RemoveAll(g.stagingRoot()); err != nil {
		return fmt.Errorf("app: очистка staging-зоны: %w", err)
	}
	g.pendingMu.Lock()
	g.pending = nil
	g.pendingMu.Unlock()
	return nil
}

// normalizeRelPath — канонический вид относительного пути (слэши, Clean,
// обрезка пробелов по краям) для сравнения и путей коммита.
func normalizeRelPath(p string) string {
	return filepath.Clean(filepath.FromSlash(strings.TrimSpace(p)))
}
