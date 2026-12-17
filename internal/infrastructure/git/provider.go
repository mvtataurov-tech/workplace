// Package git предоставляет менеджер репозитория Git поверх CLI
// (github + os/exec): инициализация, ветки, коммиты, pull request'ы.
package git

// PullRequest — информация о созданном pull request.
type PullRequest struct {
	Number int    // номер PR на GitHub
	URL    string // URL pull request
	Title  string // заголовок
	State  string // состояние (open/closed)
}

// GitProvider — интерфейс работы с git-репозиторием.
// Реализация: GitManager (вызовы git CLI через os/exec).
//
// Путь к репозиторию передаётся в конструкторе NewGitManager(path),
// поэтому все методы интерфейса работают с уже известной директорией.
type GitProvider interface {
	// Init инициализирует репозиторий (git init) и настраивает
	// автора коммитов, если он ещё не задан.
	Init() error

	// CreateBranch создаёт новую ветку и переключается на неё.
	CreateBranch(name string) error

	// Checkout переключается на существующую ветку.
	Checkout(branch string) error

	// Commit добавляет файлы (git add) и создаёт коммит (git commit).
	// Если files пуст — коммитится только уже проиндексированное.
	Commit(message string, files []string) error

	// CreatePullRequest создаёт pull request через GitHub CLI (gh):
	// из ветки source в ветку target. Требует установленный gh
	// и настроенный remote.
	CreatePullRequest(title, body, source, target string) (*PullRequest, error)

	// GetCurrentBranch возвращает имя текущей ветки.
	GetCurrentBranch() (string, error)
}
