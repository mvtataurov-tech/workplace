package tools

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/mvtataurov-tech/workplace/internal/app/agent"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/git"
)

// GitCommitter — узкий интерфейс коммита (удовлетворяется *git.GitManager).
type GitCommitter interface {
	// Commit добавляет файлы (git add) и создаёт коммит.
	Commit(message string, files []string) error
}

var _ GitCommitter = (*git.GitManager)(nil)

// GitCommitTool — создание коммита через GitManager (AGENT-GIT-03):
// git add <files> + git commit; хеш возвращается через git rev-parse HEAD.
type GitCommitTool struct {
	RootDir string // корень (рабочий каталог) проекта
	Runner  ShellExecutor
	Git     GitCommitter
}

// NewGitCommitTool создаёт инструмент git_commit.
func NewGitCommitTool(rootDir string, runner ShellExecutor, committer GitCommitter) *GitCommitTool {
	return &GitCommitTool{RootDir: rootDir, Runner: runner, Git: committer}
}

// Name — имя инструмента.
func (t *GitCommitTool) Name() string { return "git_commit" }

// Description — описание для LLM.
func (t *GitCommitTool) Description() string {
	return "Создаёт git-коммит в репозитории проекта. " +
		"Параметры: message — сообщение коммита; files — пути файлов от корня проекта " +
		"(необязательно; пустой список коммитит только уже проиндексированное). Возвращает хеш коммита."
}

// Parameters — JSON Schema аргументов.
func (t *GitCommitTool) Parameters() agent.Schema {
	return agent.Schema{
		Type: "object",
		Properties: map[string]*agent.Property{
			"message": {Type: "string", Description: "Сообщение коммита"},
			"files":   {Type: "array", Description: "Пути файлов от корня проекта (необязательно)"},
		},
		Required: []string{"message"},
	}
}

// Execute валидирует аргументы и создаёт коммит.
func (t *GitCommitTool) Execute(ctx context.Context, args map[string]any) (*agent.ToolResult, error) {
	message, err := argString(args, "message")
	if err != nil {
		return nil, err
	}
	// Пустое сообщение — предметная ошибка (цикл не прерывается).
	if strings.TrimSpace(message) == "" {
		return &agent.ToolResult{
			Output:  "git_commit: пустое сообщение коммита — укажи осмысленный message",
			IsError: true,
		}, nil
	}
	if t.Git == nil {
		return nil, fmt.Errorf("tools: git_commit: GitCommitter не задан")
	}

	// Валидация файлов: каждый путь обязан лежать внутри корня проекта
	// (SafeJoin) и существовать на диске (AGENT-SEC-01).
	files, _ := argStringSlice(args, "files")
	var missing []string
	for _, f := range files {
		full, jerr := SafeJoin(t.RootDir, f)
		if jerr != nil {
			missing = append(missing, f)
			continue
		}
		if _, serr := os.Stat(full); serr != nil {
			missing = append(missing, f)
		}
	}
	if len(missing) > 0 {
		return &agent.ToolResult{
			Output: fmt.Sprintf("git_commit: файлы не найдены в проекте: %s",
				strings.Join(missing, ", ")),
			IsError: true,
		}, nil
	}

	if err := t.Git.Commit(message, files); err != nil {
		msg := fmt.Sprintf("git_commit: %v", err)
		if errors.Is(err, git.ErrNothingToCommit) {
			msg = "git_commit: нечего коммитить — в указанных файлах и индексе нет изменений"
		}
		return &agent.ToolResult{Output: msg, IsError: true}, nil
	}

	// Хеш созданного коммита.
	hash := ""
	if t.Runner != nil {
		if res, rerr := gitRun(ctx, t.Runner, t.RootDir, "rev-parse", "HEAD"); rerr == nil && res.ExitCode == 0 {
			hash = strings.TrimSpace(res.Stdout)
		}
	}

	output := fmt.Sprintf("Коммит создан (файлов: %d)", len(files))
	if hash != "" {
		output = fmt.Sprintf("Коммит %s создан (файлов: %d)", hash, len(files))
	} else {
		output += " — хеш недоступен (rev-parse не выполнен)"
	}
	return &agent.ToolResult{
		Output:   output,
		Metadata: map[string]any{"commit": hash, "files": len(files)},
	}, nil
}
