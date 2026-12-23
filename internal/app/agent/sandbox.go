// AGENT-SEC-04/05: песочница shell_exec и защита файловой системы.
//
// Sandbox объединяет safeJoin (защита от path traversal), проверку blocked_paths,
// контроль символьных ссылок вне рабочей директории, лимит размера записываемых
// файлов, атомарную запись (временный файл + rename) и усечение вывода shell.
package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Sandbox — песочница файковых и shell-операций агента внутри рабочей директории.
type Sandbox struct {
	root   string
	policy SecurityPolicy // нормализованная политика (withDefaults применены)
}

// NewSandbox создаёт песочницу с корнем root. policy может быть nil
// (DefaultSecurityPolicy); невалидные regex-паттерны возвращаются ошибкой сразу.
func NewSandbox(root string, policy *SecurityPolicy) (*Sandbox, error) {
	if strings.TrimSpace(root) == "" {
		return nil, fmt.Errorf("agent: sandbox: пустой корень проекта")
	}
	pol := DefaultSecurityPolicy()
	if policy != nil {
		pol = *policy
	}
	pol = pol.withDefaults()
	if err := pol.Compile(); err != nil {
		return nil, err
	}
	return &Sandbox{root: root, policy: pol}, nil
}

// Root — корень песочницы.
func (s *Sandbox) Root() string { return s.root }

// Policy — копия нормализованной политики песочницы.
func (s *Sandbox) Policy() SecurityPolicy {
	out := s.policy
	return out
}

// safeJoinPath объединяет путь с корнем и защищает от path traversal: результат
// обязан находиться внутри root (относительный или абсолютный путь).
func safeJoinPath(root, p string) (string, error) {
	if strings.TrimSpace(p) == "" {
		return "", fmt.Errorf("agent: sandbox: пустой путь")
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("agent: sandbox: корень %q: %w", root, err)
	}
	candidate := filepath.Clean(p)
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(absRoot, candidate)
	} else {
		candidate = filepath.Clean(candidate)
	}
	rel, err := filepath.Rel(absRoot, candidate)
	if err != nil {
		return "", fmt.Errorf("agent: sandbox: путь %q: %w", p, err)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", &BlockedPathError{Path: candidate, Pattern: "path traversal"}
	}
	return candidate, nil
}

// ResolvePath разрешает путь от корня проекта с полным набором проверок:
//  1. safeJoin — путь обязан остаться внутри root (path traversal);
	//  2. символьные ссылки — разрешённый через EvalSymlinks путь обязан остаться
	//     внутри root (symlink escape);
	//  3. blocked_paths — ни один заблокированный каталог не содержит путь.
func (s *Sandbox) ResolvePath(p string) (string, error) {
	candidate, err := safeJoinPath(s.root, p)
	if err != nil {
		return "", err
	}
	resolved, err := resolveSymlinks(s.root, candidate)
	if err != nil {
		return "", err
	}
	if pat, blocked := s.policy.BlockedPathMatch(s.root, resolved); blocked {
		return "", &BlockedPathError{Path: resolved, Pattern: pat}
	}
	return resolved, nil
}

// resolveSymlinks раскрывает символьные ссылки в candidate и проверяет, что
// итоговый путь остаётся внутри root. Для ещё не существующих файлов раскрывается
// ближайший существующий предок, а хвост отсутствующих компонентов доклеивается.
func resolveSymlinks(root, candidate string) (string, error) {
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		realRoot = root // корень не существует — проверять нечего
	}

	// Ближайший существующий предок candidate.
	dir := candidate
	var missing []string
	for {
		if _, statErr := os.Lstat(dir); statErr == nil {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		missing = append([]string{filepath.Base(dir)}, missing...)
		dir = parent
	}

	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return candidate, nil // раскрывать нечего — оставляем как есть
	}
	resolved := filepath.Join(append([]string{realDir}, missing...)...)

	rel, err := filepath.Rel(realRoot, resolved)
	if err == nil && (rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
		return "", &SymlinkEscapeError{Path: candidate}
	}
	return resolved, nil
}

// CheckCommand проверяет shell-команду по политике песочницы (blacklist →
// whitelist). Ограничение по времени и усечение вывода обеспечивает вызывающая
// сторона (context.WithTimeout + TruncateOutput).
func (s *Sandbox) CheckCommand(command string) error {
	return s.policy.CheckCommand(command)
}

// TruncateOutput обрезает вывод shell-команды до MaxShellOutput байт по
// границе rune и добавляет пометку усечения. Возвращает (вывод, truncated).
func (s *Sandbox) TruncateOutput(output string) (string, bool) {
	limit := s.policy.MaxShellOutput
	if limit <= 0 || len(output) <= limit {
		return output, false
	}
	const marker = "\n[output truncated]"
	cut := limit - len(marker)
	if cut < 0 {
		cut = 0
	}
	// Обрезаем по границе rune.
	for cut > 0 && !isValidRuneStart(output[cut]) {
		cut--
	}
	return output[:cut] + marker, true
}

// isValidRuneStart — байт не является продолжением UTF-8 последовательности.
func isValidRuneStart(b byte) bool { return b&0xC0 != 0x80 }

// CheckFileSize проверяет размер записываемых данных по MaxFileSize политики.
func (s *Sandbox) CheckFileSize(size int64) error {
	return s.policy.CheckFileSize(size)
}

// WriteFile атомарно записывает данные в файл внутри песочницы:
//  1. проверка лимита размера (max_file_size);
	//  2. ResolvePath — traversal, symlink escape, blocked_paths;
	//  3. запись во временный файл того же каталога + rename (атомарность).
//
// При сбое временный файл удаляется; целевой файл остаётся прежним.
func (s *Sandbox) WriteFile(p string, data []byte, perm os.FileMode) error {
	if err := s.policy.CheckFileSize(int64(len(data))); err != nil {
		return err
	}
	resolved, err := s.ResolvePath(p)
	if err != nil {
		return err
	}
	dir := filepath.Dir(resolved)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("agent: sandbox: создание каталога %s: %w", dir, err)
	}

	tmp, err := os.CreateTemp(dir, "."+filepath.Base(resolved)+".tmp-*")
	if err != nil {
		return fmt.Errorf("agent: sandbox: временный файл в %s: %w", dir, err)
	}
	tmpName := tmp.Name()
	defer func() {
		if tmpName != "" {
			_ = os.Remove(tmpName) // no-op после успешного rename
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("agent: sandbox: запись %s: %w", tmpName, err)
	}
	if perm == 0 {
		perm = 0o644
	}
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return fmt.Errorf("agent: sandbox: chmod %s: %w", tmpName, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("agent: sandbox: закрытие %s: %w", tmpName, err)
	}
	if err := os.Rename(tmpName, resolved); err != nil {
		return fmt.Errorf("agent: sandbox: rename %s → %s: %w", tmpName, resolved, err)
	}
	tmpName = "" // успешный rename — удалять уже нечего
	return nil
}
