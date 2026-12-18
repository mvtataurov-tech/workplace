package git

import (
	"bytes"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// Классифицированные ошибки менеджера.
var (
	// ErrGitNotFound — исполняемый файл git не найден в PATH.
	ErrGitNotFound = errors.New("git: исполняемый файл git не найден в PATH")

	// ErrNothingToCommit — в рабочем дереве нечего коммитить.
	ErrNothingToCommit = domain.ErrNothingToCommit

	// ErrGHNotFound — GitHub CLI (gh) не установлен; нужен для pull request'ов.
	ErrGHNotFound = errors.New("git: GitHub CLI (gh) не найден — нужен для создания pull request")

	// ErrNotGitRepo — директория не является рабочим деревом git
	// (нет .git, bare-репозиторий или мусорный путь). Коммит вслепую
	// в таком состоянии дал бы непонятную ошибку от самого git.
	ErrNotGitRepo = errors.New("git: директория не является git-репозиторием (рабочим деревом)")

	// ErrGitMergeConflict — репозиторий находится в состоянии слияния
	// (git status показывает «MERGING»). TUI должен предупредить
	// пользователя и разрешить конфликт, а не коммитить маркеры вслепую.
	ErrGitMergeConflict = errors.New("git: идёт слияние (MERGING) — разрешите конфликт перед коммитом")
)

// GitManager — реализация GitProvider через git CLI (os/exec).
type GitManager struct {
	path   string           // директория репозитория
	bin    string           // имя/путь бинарника git (поле открыто для тестов)
	logger func(cmd string) // хук логирования команд (опционально)
}

// Проверка реализации интерфейса на этапе компиляции.
var _ GitProvider = (*GitManager)(nil)

// NewGitManager создаёт менеджер репозитория в указанной директории.
func NewGitManager(path string) *GitManager {
	return &GitManager{
		path: path,
		bin:  "git",
	}
}

// Path возвращает директорию репозитория.
func (g *GitManager) Path() string {
	return g.path
}

// SetLogger устанавливает хук логирования: функция вызывается
// перед каждой выполнением git-команды (удобно для отладки и TUI).
func (g *GitManager) SetLogger(logger func(cmd string)) {
	g.logger = logger
}

// Init инициализирует репозиторий (git init, идемпотентен —
// повторный вызов не повреждает существующий .git) и настраивает
// автора коммитов.
func (g *GitManager) Init() error {
	if _, err := g.run("init"); err != nil {
		return err
	}
	return g.ensureIdentity()
}

// CreateBranch создаёт новую ветку и переключается на неё
// (git checkout -b <name>).
func (g *GitManager) CreateBranch(name string) error {
	if strings.TrimSpace(name) == "" {
		return fmt.Errorf("git: пустое имя ветки")
	}
	_, err := g.run("checkout", "-b", name)
	return err
}

// Checkout переключается на существующую ветку.
func (g *GitManager) Checkout(branch string) error {
	if strings.TrimSpace(branch) == "" {
		return fmt.Errorf("git: пустое имя ветки")
	}
	_, err := g.run("checkout", branch)
	return err
}

// Commit добавляет файлы в индекс и создаёт коммит.
func (g *GitManager) Commit(message string, files []string) error {
	if strings.TrimSpace(message) == "" {
		return fmt.Errorf("git: пустое сообщение коммита")
	}

	// Состояние репозитория до stage/commit: рабочее дерево и отсутствие
	// незавершённого слияния. Без этой проверки «git diff --cached --quiet»
	// ведёт себя некорректно в состоянии конфликта (часть отличий уже в
	// индексе), а коммит мог бы зафиксировать маркеры конфликтов.
	if err := g.ensureCommittable(); err != nil {
		return err
	}

	// Автор коммита должен быть настроен (локально в репозитории).
	if err := g.ensureIdentity(); err != nil {
		return err
	}

	// git add -- <files...> (-- защищает от файлов, начинающихся с дефиса).
	if len(files) > 0 {
		args := append([]string{"add", "--"}, files...)
		if _, err := g.run(args...); err != nil {
			return err
		}
	}

	// Нечего коммитить? Проверка НЕ зависит от локали git:
	// «git diff --cached --quiet» возвращает код 0, когда в индексе нет
	// отличий (и любой другой код — когда отличия есть или команда не
	// применима, например, репозиторий без коммитов — тогда коммит
	// пробует сам git).
	if _, err := g.run("diff", "--cached", "--quiet"); err == nil {
		return ErrNothingToCommit
	}

	// --no-verify: пропускаем pre-commit/post-commit хуки.
	//
	// Безопасность: автоматические коммиты создаёт ИИ (CodeGenerator,
	// StageManager) от лица репозитория. Хуки — это исполняемый код из
	// .git/hooks, который мог быть положен или изменён кем угодно с правом
	// записи в репозиторий (клонированный чужой проект, скомпрометированный
	// remote). Запускать его при каждой автогенерации — поверхность атаки
	// для выполнения непроверенного кода без ведома пользователя.
	// Хуки по-прежнему выполняются, когда человек коммитит вручную.
	_, err := g.run("commit", "--no-verify", "-m", message)
	return err
}

// ensureCommittable проверяет состояние репозитория перед коммитом:
//
//  1. «git rev-parse --is-inside-work-tree» — мы внутри рабочего дерева.
//     Если команда падает или возвращает не «true» (нет .git, bare-репо,
//     мусорный путь) — ErrNotGitRepo.
//  2. MERGE_HEAD существует ⇔ git status показывает «MERGING» — идёт
//     слияние; возвращаем ErrGitMergeConflict, чтобы TUI предупредил
//     пользователя вместо коммита вслепую. Проверка по MERGE_HEAD
//     (rev-parse), а не по тексту «git status», не зависит от локали git.
func (g *GitManager) ensureCommittable() error {
	out, err := g.run("rev-parse", "--is-inside-work-tree")
	if err != nil || strings.TrimSpace(out) != "true" {
		return fmt.Errorf("%w: %s", ErrNotGitRepo, g.path)
	}

	// MERGE_HEAD есть только во время слияния (merge/cherry-pick/rebase).
	if _, err := g.run("rev-parse", "-q", "--verify", "MERGE_HEAD"); err == nil {
		return fmt.Errorf("%w: репозиторий %s в состоянии MERGING — разрешите конфликт и закоммитьте результат", ErrGitMergeConflict, g.path)
	}
	return nil
}

// GetCurrentBranch возвращает имя текущей ветки.
func (g *GitManager) GetCurrentBranch() (string, error) {
	return g.run("rev-parse", "--abbrev-ref", "HEAD")
}

// CreatePullRequest создаёт pull request через GitHub CLI (gh):
// из ветки source в ветку target. gh печатает URL созданного PR —
// извлекаем его и номер.
func (g *GitManager) CreatePullRequest(title, body, source, target string) (*PullRequest, error) {
	if strings.TrimSpace(title) == "" || source == "" || target == "" {
		return nil, fmt.Errorf("git: для pull request нужны title, source и target")
	}

	g.logCommand(fmt.Sprintf("gh pr create --title %q --base %s --head %s", title, target, source))

	cmd := exec.Command("gh", "pr", "create",
		"--title", title,
		"--body", body,
		"--base", target,
		"--head", source,
	)
	cmd.Dir = g.path

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		// gh не установлен.
		var execErr *exec.Error
		if errors.As(err, &execErr) && errors.Is(execErr.Err, exec.ErrNotFound) {
			return nil, ErrGHNotFound
		}
		return nil, classifyError("pr create", err, stderr.String())
	}

	// gh печатает URL созданного pull request'а.
	url := strings.TrimSpace(stdout.String())
	return parsePullRequestURL(url, title), nil
}

// parsePullRequestURL извлекает номер и URL из ссылки вида
// https://github.com/owner/repo/pull/42.
func parsePullRequestURL(rawURL, title string) *PullRequest {
	pr := &PullRequest{
		Title: title,
		URL:   rawURL,
		State: "open",
	}

	segments := strings.Split(strings.TrimRight(rawURL, "/"), "/")
	if last := segments[len(segments)-1]; last != "" {
		if n, err := strconv.Atoi(last); err == nil {
			pr.Number = n
		}
	}
	return pr
}

// ensureIdentity гарантирует, что автор коммитов настроен.
// Проверяет локальный user.email; если не задан — выставляет
// значения по умолчанию только для этого репозитория.
func (g *GitManager) ensureIdentity() error {
	out, err := g.run("config", "user.email")
	if err == nil && strings.TrimSpace(out) != "" {
		return nil // автор уже настроен
	}

	if _, err := g.run("config", "user.name", "workplace"); err != nil {
		return err
	}
	_, err = g.run("config", "user.email", "workplace@localhost")
	return err
}

// run выполняет git-команду в директории репозитория и возвращает
// trimmed stdout. Ошибки классифицируются через classifyError.
func (g *GitManager) run(args ...string) (string, error) {
	g.logCommand("git " + strings.Join(args, " "))

	cmd := exec.Command(g.bin, args...)
	cmd.Dir = g.path

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if err != nil {
		// В классификацию передаём и stdout, и stderr: часть диагностических
		// сообщений git печатает в stdout (например, «nothing to commit,
		// working tree clean» у git commit).
		diagnostic := strings.TrimSpace(stdout.String()) + "\n" + stderr.String()
		return stdout.String(), classifyError(strings.Join(args, " "), err, diagnostic)
	}
	return strings.TrimSpace(stdout.String()), nil
}

// logCommand отправляет описание команды в хук логирования.
func (g *GitManager) logCommand(cmd string) {
	if g.logger != nil {
		g.logger(cmd)
	}
}

// classifyError классифицирует ошибку выполнения git-команды:
// бинарник не найден, конфликт слияния, нечего коммитить, прочее.
func classifyError(op string, err error, diagnostic string) error {
	// Бинарник git (или gh) не найден в PATH.
	if errors.Is(err, exec.ErrNotFound) {
		return fmt.Errorf("%w (%v)", ErrGitNotFound, err)
	}

	diagnostic = strings.TrimSpace(diagnostic)
	lower := strings.ToLower(diagnostic)

	// Конфликт слияния / переключения веток.
	if strings.Contains(lower, "conflict") {
		return fmt.Errorf("git %s: конфликт слияния: %s", op, diagnostic)
	}

	// Нечего коммитить — fallback по тексту сообщения (основная проверка
	// в Commit — «git diff --cached --quiet», не зависящая от локали).
	// Английский и русский варианты (зависят от локали git).
	if strings.Contains(lower, "nothing to commit") ||
		strings.Contains(diagnostic, "нечего коммитить") {
		return fmt.Errorf("%w (%s)", ErrNothingToCommit, diagnostic)
	}

	// Прочие ошибки — с диагностикой для отладки.
	if diagnostic != "" {
		return fmt.Errorf("git %s: %w: %s", op, err, diagnostic)
	}
	return fmt.Errorf("git %s: %w", op, err)
}

// PullRequestState возвращает состояние pull request ветки через gh:
// «OPEN», «MERGED» или «CLOSED». Если PR для ветки ещё нет — пустая
// строка без ошибки. Нужен таск-трекеру для синхронизации статусов.
func (g *GitManager) PullRequestState(branch string) (string, error) {
	if strings.TrimSpace(branch) == "" {
		return "", fmt.Errorf("git: пустое имя ветки")
	}
	g.logCommand(fmt.Sprintf("gh pr view %s --json state", branch))

	cmd := exec.Command("gh", "pr", "view", branch, "--json", "state", "-q", ".state")
	cmd.Dir = g.path

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		var execErr *exec.Error
		if errors.As(err, &execErr) && errors.Is(execErr.Err, exec.ErrNotFound) {
			return "", ErrGHNotFound
		}
		// «no pull requests found for branch …» — PR ещё не создан.
		if strings.Contains(strings.ToLower(stderr.String()), "no pull requests found") {
			return "", nil
		}
		return "", classifyError("pr view", err, stderr.String())
	}
	return strings.ToUpper(strings.TrimSpace(stdout.String())), nil
}
