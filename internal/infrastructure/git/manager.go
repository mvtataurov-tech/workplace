package git

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/pkg/metrics"
	"github.com/mvtataurov-tech/workplace/internal/pkg/ttlcache"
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

// prStateTTL — время жизни кэша состояний PR. Состояния меняются редко
// (создание/merge PR), а TUI может запрашивать их на каждой перерисовке;
// 30 секунд убирают дублирующие вызовы gh без заметного устаревания.
const prStateTTL = 30 * time.Second

// GitManager — реализация GitProvider через git CLI (os/exec).
type GitManager struct {
	path   string           // директория репозитория
	bin    string           // имя/путь бинарника git (поле открыто для тестов)
	logger func(cmd string) // хук логирования команд (опционально)

	// prCache — TTL-кэш состояний PR по имени ветки (nil — без кэша,
	// например, если GitManager собран литералом в тестах).
	prCache *ttlcache.Cache[string]
}

// Проверка реализации интерфейса на этапе компиляции.
var _ GitProvider = (*GitManager)(nil)

// NewGitManager создаёт менеджер репозитория в указанной директории.
func NewGitManager(path string) *GitManager {
	return &GitManager{
		path:    path,
		bin:     "git",
		prCache: ttlcache.New[string](prStateTTL),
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

// ErrStashNotFound — stash с указанным OID не найден в списке
// (уже применён или удалён).
var ErrStashNotFound = errors.New("git: stash не найден (уже применён или удалён)")

// IsRepo сообщает, что директория — рабочее дерево git.
func (g *GitManager) IsRepo() bool {
	out, err := g.run("rev-parse", "--is-inside-work-tree")
	return err == nil && strings.TrimSpace(out) == "true"
}

// HasCommits сообщает, что в репозитории есть хотя бы один коммит
// (HEAD разрешается). Без коммитов изоляция ветками невозможна.
func (g *GitManager) HasCommits() bool {
	_, err := g.run("rev-parse", "--verify", "HEAD")
	return err == nil
}

// workplaceDir — служебный каталог workplace (сессии, логи, кэш).
// Не участвует в изоляции: это локальные артефакты, а не код пользователя;
// stash/pop на них спотыкался бы о пересозданные во время работы файлы.
const workplaceDir = ".workplace"

// repoWithoutWorkplace — pathspec «весь репозиторий, кроме служебных каталогов».
//
// «:/» — от корня репозитория, а не от g.path: проект может лежать в
// подкаталоге, а checkout/reset всегда действуют на всё дерево.
// «.workplac[e]» — glob вместо буквального имени: на буквальное имя
// игнорируемого каталога git add/stash отвечают ошибкой «paths are ignored».
var repoWithoutWorkplace = []string{":/", ":(top,exclude,glob)**/" + workplaceDir[:len(workplaceDir)-1] + "[e]/**"}

// StashPush сохраняет незакоммиченные изменения, включая untracked-файлы
// (-u), в stash с сообщением. Возвращает OID созданного stash; пустая
// строка — рабочее дерево было чистым, ничего не сохранено (pop не нужен).
// Служебный каталог .workplace не stash'ится.
func (g *GitManager) StashPush(message string) (string, error) {
	if strings.TrimSpace(message) == "" {
		return "", fmt.Errorf("git: пустое сообщение stash")
	}
	// Проверка чистоты по porcelain не зависит от локали git
	// («No local changes to save» различается по языкам).
	out, err := g.run(append([]string{"status", "--porcelain", "--"}, repoWithoutWorkplace...)...)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(out) == "" {
		return "", nil
	}
	args := append([]string{"stash", "push", "-u", "-m", message, "--"}, repoWithoutWorkplace...)
	if _, err := g.run(args...); err != nil {
		return "", err
	}
	return g.run("rev-parse", "--verify", "stash@{0}")
}

// StashPop применяет и удаляет stash с указанным OID. Поиск по OID, а не
// по позиции: поверх за время работы мог быть добавлен чужой stash.
// Пустой ref — no-op; отсутствующий stash — ErrStashNotFound.
func (g *GitManager) StashPop(ref string) error {
	if strings.TrimSpace(ref) == "" {
		return nil
	}
	out, err := g.run("stash", "list", "--format=%H")
	if err != nil {
		return err
	}
	idx := -1
	for i, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(line) == ref {
			idx = i
			break
		}
	}
	if idx < 0 {
		return fmt.Errorf("%w: %s", ErrStashNotFound, ref)
	}
	_, err = g.run("stash", "pop", fmt.Sprintf("stash@{%d}", idx))
	return err
}

// DeleteBranch удаляет ветку; force — удалить и неслитую (-D).
func (g *GitManager) DeleteBranch(name string, force bool) error {
	if strings.TrimSpace(name) == "" {
		return fmt.Errorf("git: пустое имя ветки")
	}
	flag := "-d"
	if force {
		flag = "-D"
	}
	_, err := g.run("branch", flag, name)
	return err
}

// Merge вливает ветку в текущую (git merge --no-edit).
// Конфликт возвращается ошибкой (classifyError), состояние MERGING
// сохраняется — вызывающий решает, отменить ли слияние через MergeAbort.
func (g *GitManager) Merge(branch string) error {
	if strings.TrimSpace(branch) == "" {
		return fmt.Errorf("git: пустое имя ветки")
	}
	_, err := g.run("merge", "--no-edit", branch)
	return err
}

// MergeAbort отменяет незавершённое слияние (git merge --abort).
func (g *GitManager) MergeAbort() error {
	_, err := g.run("merge", "--abort")
	return err
}

// CommitAll индексирует все изменения (git add -A) и коммитит их.
// Чистое дерево — ErrNothingToCommit. Служебный каталог .workplace
// не коммитится.
func (g *GitManager) CommitAll(message string) error {
	if err := g.ensureCommittable(); err != nil {
		return err
	}
	// Заранее проиндексированные пользователем файлы .workplace не должны
	// попасть в коммит агента (и пропасть при отмене вместе с его веткой).
	if _, err := g.run("reset", "-q", "--", ":(top,glob)**/"+workplaceDir+"/**"); err != nil {
		return err
	}
	args := append([]string{"add", "-A", "--"}, repoWithoutWorkplace...)
	if _, err := g.run(args...); err != nil {
		return err
	}
	return g.Commit(message, nil)
}

// DiscardAll возвращает отслеживаемые файлы к HEAD и удаляет untracked
// (кроме игнорируемых). Каталоги .workplace не затрагиваются: артефакты и
// настройки пользователя в них не сохраняются в stash, поэтому reset --hard
// уничтожил бы их. Применять только когда остальные изменения пользователя
// предварительно сохранены в stash.
func (g *GitManager) DiscardAll() error {
	// git restore с пустым набором путей завершается ошибкой — сначала проверка.
	if _, err := g.run(append([]string{"diff", "--quiet", "HEAD", "--"}, repoWithoutWorkplace...)...); err != nil {
		args := append([]string{"restore", "--source=HEAD", "--staged", "--worktree", "--"}, repoWithoutWorkplace...)
		if _, err := g.run(args...); err != nil {
			return err
		}
	}
	_, err := g.run(append([]string{"clean", "-fd", "-e", workplaceDir, "--"}, repoWithoutWorkplace...)...)
	return err
}

// HasNewCommits сообщает, есть ли в branch коммиты, которых нет в base.
func (g *GitManager) HasNewCommits(base, branch string) (bool, error) {
	out, err := g.run("rev-list", "--count", base+".."+branch)
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(out) != "0", nil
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
	// Безопасность: автоматические коммиты создаёт ИИ (CodeGenerator, StageManager)
	// от лица репозитория. Хуки — это исполняемый код из .git/hooks, который
	// мог быть положен или изменён кем угодно с правом записи в репозиторий
	// (клонированный чужой проект, скомпрометированный remote). Запускать его
	// при каждой автогенерации — поверхность атаки для выполнения непроверенного
	// кода без ведома пользователя. Хуки по-прежнему выполняются, когда человек
	// коммитит вручную.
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

	start := time.Now()
	err := cmd.Run()
	metrics.ObserveOp("git.pr_create", time.Since(start))
	if err != nil {
		// gh не установлен.
		var execErr *exec.Error
		if errors.As(err, &execErr) && errors.Is(execErr.Err, exec.ErrNotFound) {
			metrics.IncErrors("git.pr_create", "not_found")
			return nil, ErrGHNotFound
		}
		metrics.IncErrors("git.pr_create", "exec")
		return nil, classifyError("pr create", err, stderr.String())
	}

	// Состояние ветки изменилось — сбрасываем кэшированный статус PR.
	if g.prCache != nil {
		g.prCache.Delete(source)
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
// Длительность каждой команды пишется в метрики (op = git.<подкоманда>).
func (g *GitManager) run(args ...string) (string, error) {
	g.logCommand("git " + strings.Join(args, " "))

	cmd := exec.Command(g.bin, args...)
	cmd.Dir = g.path

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	op := "git." + gitOpName(args)
	start := time.Now()
	err := cmd.Run()
	metrics.ObserveOp(op, time.Since(start))
	if err != nil {
		metrics.IncErrors(op, "exec")
		// В классификацию передаём и stdout, и stderr: часть диагностических
		// сообщений git печатает в stdout (например, «nothing to commit,
		// working tree clean» у git commit).
		diagnostic := strings.TrimSpace(stdout.String()) + "\n" + stderr.String()
		return stdout.String(), classifyError(strings.Join(args, " "), err, diagnostic)
	}
	return strings.TrimSpace(stdout.String()), nil
}

// gitOpName — имя операции для метрик: первый аргумент без дефиса
// (подкоманда git), при отсутствии — «unknown».
func gitOpName(args []string) string {
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			return a
		}
	}
	if len(args) > 0 {
		return args[0]
	}
	return "unknown"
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
//
// Делегирует PullRequestStateCtx с context.Background().
//
// Результаты кэшируются на prStateTTL: TUI может запрашивать состояния
// на каждой перерисовке, а gh pr view — внешний процесс (~100–300 мс).
func (g *GitManager) PullRequestState(branch string) (string, error) {
	return g.PullRequestStateCtx(context.Background(), branch)
}

// PullRequestStateCtx — PullRequestState с контекстом отмены: процесс gh
// запускается через exec.CommandContext и убивается по cancel, а ошибка
// нормализуется к ctx.Err(). Таск-трекер (app.taskGit через необязательный
// интерфейс ctxPullRequestStater) использует этот вариант, чтобы
// конкурентная синхронизация статусов не зависала на gh-процессах при
// закрытии приложения.
func (g *GitManager) PullRequestStateCtx(ctx context.Context, branch string) (string, error) {
	if strings.TrimSpace(branch) == "" {
		return "", fmt.Errorf("git: пустое имя ветки")
	}

	if g.prCache != nil {
		if state, ok := g.prCache.Get(branch); ok {
			return state, nil // в кэше и «», если PR для ветки нет
		}
	}

	g.logCommand(fmt.Sprintf("gh pr view %s --json state", branch))

	cmd := exec.CommandContext(ctx, "gh", "pr", "view", branch, "--json", "state", "-q", ".state")
	cmd.Dir = g.path

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	start := time.Now()
	err := cmd.Run()
	metrics.ObserveOp("git.pr_view", time.Since(start))

	if err != nil {
		// Отмена во время выполнения: gh-процесс уже убит
		// exec.CommandContext — возвращаем ошибку контекста, а не
		// «signal: killed» от убитого процесса.
		if ctxErr := ctx.Err(); ctxErr != nil {
			metrics.IncErrors("git.pr_view", "canceled")
			return "", ctxErr
		}
		var execErr *exec.Error
		if errors.As(err, &execErr) && errors.Is(execErr.Err, exec.ErrNotFound) {
			metrics.IncErrors("git.pr_view", "not_found")
			return "", ErrGHNotFound
		}
		// «no pull requests found for branch …» — PR ещё не создан.
		if strings.Contains(strings.ToLower(stderr.String()), "no pull requests found") {
			g.cachePRState(branch, "")
			return "", nil
		}
		metrics.IncErrors("git.pr_view", "exec")
		return "", classifyError("pr view", err, stderr.String())
	}

	state := strings.ToUpper(strings.TrimSpace(stdout.String()))
	g.cachePRState(branch, state)
	return state, nil
}

func (g *GitManager) cachePRState(branch, state string) {
	if g.prCache != nil {
		g.prCache.Set(branch, state)
	}
}

// InvalidatePRCache сбрасывает кэш состояний PR: явная синхронизация
// статусов должна видеть актуальные состояния, а не закэшированные для
// частых перерисовок TUI.
func (g *GitManager) InvalidatePRCache() {
	if g.prCache != nil {
		g.prCache.Clear()
	}
}

// PullRequestStates возвращает состояния PR для всех веток ОДНИМ вызовом
// gh pr list (batch-режим вместо N процессов gh pr view). В ответе — только
// запрошенные ветки; у ветки без PR значение «».
//
// Делегирует PullRequestStatesCtx с context.Background().
//
// Реализует необязательный интерфейс batchPRStater, который проверяет
// TaskService.SyncStatuses через type assertion: синхронизация 50 веток
// превращается из 50 внешних процессов в один (~1–2 с вместо ~10–15 с).
func (g *GitManager) PullRequestStates(branches []string) (map[string]string, error) {
	return g.PullRequestStatesCtx(context.Background(), branches)
}

// PullRequestStatesCtx — PullRequestStates с контекстом отмены: gh pr list
// запускается через exec.CommandContext и убивается по cancel. app-слой
// находит этот вариант через необязательный интерфейс ctxBatchPRStater
// (предпочитается legacy batchPRStater).
func (g *GitManager) PullRequestStatesCtx(ctx context.Context, branches []string) (map[string]string, error) {
	out := make(map[string]string, len(branches))

	var misses []string
	for _, branch := range branches {
		if strings.TrimSpace(branch) == "" {
			continue
		}
		if g.prCache != nil {
			if state, ok := g.prCache.Get(branch); ok {
				out[branch] = state
				continue
			}
		}
		misses = append(misses, branch)
	}

	if len(misses) == 0 {
		return out, nil
	}

	g.logCommand("gh pr list --state all --json headRefName,state")

	cmd := exec.CommandContext(ctx, "gh", "pr", "list",
		"--state", "all",
		"--json", "headRefName,state",
		"--limit", "1000",
	)
	cmd.Dir = g.path

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	start := time.Now()
	err := cmd.Run()
	metrics.ObserveOp("git.pr_list", time.Since(start))
	if err != nil {
		// Отмена: gh-процесс убит exec.CommandContext.
		if ctxErr := ctx.Err(); ctxErr != nil {
			metrics.IncErrors("git.pr_list", "canceled")
			return nil, ctxErr
		}
		var execErr *exec.Error
		if errors.As(err, &execErr) && errors.Is(execErr.Err, exec.ErrNotFound) {
			metrics.IncErrors("git.pr_list", "not_found")
			return nil, ErrGHNotFound
		}
		metrics.IncErrors("git.pr_list", "exec")
		return nil, classifyError("pr list", err, stderr.String())
	}

	states, perr := parsePRListJSON(stdout.Bytes())
	if perr != nil {
		return nil, fmt.Errorf("git: разбор вывода gh pr list: %w", perr)
	}

	for _, branch := range misses {
		state := states[branch] // «» — PR для ветки не найден
		out[branch] = state
		g.cachePRState(branch, state)
	}
	return out, nil
}

// parsePRListJSON разбирает вывод `gh pr list --json headRefName,state`
// в карту branch → STATE (верхний регистр, как у gh pr view).
func parsePRListJSON(data []byte) (map[string]string, error) {
	var items []struct {
		HeadRefName string `json:"headRefName"`
		State       string `json:"state"`
	}
	if err := json.Unmarshal(data, &items); err != nil {
		return nil, err
	}
	out := make(map[string]string, len(items))
	for _, it := range items {
		if it.HeadRefName != "" {
			out[it.HeadRefName] = strings.ToUpper(it.State)
		}
	}
	return out, nil
}
