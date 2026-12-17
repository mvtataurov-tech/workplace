// Package shell предоставляет Shell Runner — выполнение команд сборки
// и деплоя в блокирующем режиме (Run) или с построчным стримингом вывода
// (Stream). Используется TUI-панелью Build (code_view) и прикладным слоем.
package shell

import (
	"context"
	"time"
)

// ShellResult — результат блокирующего выполнения команды.
type ShellResult struct {
	Command  string        // выполненная команда
	Stdout   string        // перехваченный stdout
	Stderr   string        // перехваченный stderr
	ExitCode int           // код возврата процесса
	Duration time.Duration // время выполнения
}

// ShellRunner — интерфейс раннера shell-команд.
//
// Run выполняет команду до завершения и возвращает весь вывод.
// Stream запускает команду и отдаёт построчный stdout и stderr
// через отдельные каналы (закрываются после завершения процесса).
type ShellRunner interface {
	// Run выполняет команду блокирующе.
	Run(ctx context.Context, command, workDir string) (*ShellResult, error)

	// Stream запускает команду с построчным стримингом вывода.
	// Возвращает каналы stdout и stderr; ошибка != nil означает,
	// что процесс даже не запустился (например, команда не найдена).
	Stream(ctx context.Context, command, workDir string) (<-chan string, <-chan string, error)
}

// ErrorShellRunner — расширение ShellRunner: StreamEx дополнительно
// возвращает канал с ошибкой завершения команды (ненулевой код возврата,
// таймаут, отмена через context). Используется TUI, чтобы показать итог
// сборки в code_view панели.
type ErrorShellRunner interface {
	ShellRunner

	// StreamEx — как Stream, но с третьим каналом ошибок завершения.
	// Канал done закрывается одним значением: nil при успехе или
	// *ExitError / *TimeoutError / ошибка отмены.
	StreamEx(ctx context.Context, command, workDir string) (stdout, stderr <-chan string, done <-chan error, err error)
}
