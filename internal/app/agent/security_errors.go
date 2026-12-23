package agent

import (
	"errors"
	"fmt"
	"time"
)

// Типизированные ошибки подсистемы безопасности (AGENT-SEC-01..07) в том же
// стиле, что и ошибки ядра агента: sentinel для errors.Is + структура с
// контекстом для errors.As; цепочка сохраняется через Unwrap.
type (
	// ErrApprovalTimeout — пользователь не подтвердил операцию за отведённое время.
	ErrApprovalTimeout = errors.New("agent: approval timeout")
	// ErrApprovalRejected — операция не подтверждена пользователем (или
	// подтверждение невозможно: нет callback при высоком риске — fail-closed).
	ErrApprovalRejected = errors.New("agent: approval rejected")
	// ErrBlockedCommand — команда совпала с blacklist (blocked_commands).
	ErrBlockedCommand = errors.New("agent: blocked command")
	// ErrCommandNotAllowed — команда не вошла в whitelist (allowed_commands).
	ErrCommandNotAllowed = errors.New("agent: command not allowed")
	// ErrBlockedPath — путь попадает под заблокированный каталог (blocked_paths).
	ErrBlockedPath = errors.New("agent: blocked path")
	// ErrFileTooLarge — записываемые данные превысили max_file_size.
	ErrFileTooLarge = errors.New("agent: file too large")
	// ErrSymlinkEscape — символьная ссылка выводит за пределы рабочей директории.
	ErrSymlinkEscape = errors.New("agent: symlink escape")
	// ErrUsageLimitReached — исчерпан лимит токенов или стоимости сессии.
	ErrUsageLimitReached = errors.New("agent: usage limit reached")
)

// ApprovalTimeoutError — истёк таймаут подтверждения операции.
type ApprovalTimeoutError struct {
	ToolName string        // инструмент, ожидавший подтверждения
	Timeout  time.Duration // настроенный таймаут
}

func (e *ApprovalTimeoutError) Error() string {
	return fmt.Sprintf("agent: подтверждение %q не получено за %s", e.ToolName, e.Timeout)
}

// Unwrap — для errors.Is(err, ErrApprovalTimeout).
func (e *ApprovalTimeoutError) Unwrap() error { return ErrApprovalTimeout }

// ApprovalRejectedError — операцию отклонил пользователь (или fail-closed при
// отсутствии callback).
type ApprovalRejectedError struct {
	ToolName string // инструмент, чей вызов отклонён
}

func (e *ApprovalRejectedError) Error() string {
	return fmt.Sprintf("agent: операция %q не подтверждена пользователем", e.ToolName)
}

// Unwrap — для errors.Is(err, ErrApprovalRejected).
func (e *ApprovalRejectedError) Unwrap() error { return ErrApprovalRejected }

// BlockedCommandError — команда заблокирована blacklist-паттерном.
type BlockedCommandError struct {
	Pattern string // сработавший regex из blocked_commands
	Command string // исходная команда
}

func (e *BlockedCommandError) Error() string {
	return fmt.Sprintf("agent: команда %q заблокирована политикой (паттерн %q)", e.Command, e.Pattern)
}

// Unwrap — для errors.Is(err, ErrBlockedCommand).
func (e *BlockedCommandError) Unwrap() error { return ErrBlockedCommand }

// CommandNotAllowedError — сегмент команды не разрешён whitelist-паттернами.
type CommandNotAllowedError struct {
	Command string // исходная команда целиком
	Segment string // сегмент, не прошедший проверку
}

func (e *CommandNotAllowedError) Error() string {
	return fmt.Sprintf("agent: команда %q не разрешена: сегмент %q отсутствует в allowed_commands", e.Command, e.Segment)
}

// Unwrap — для errors.Is(err, ErrCommandNotAllowed).
func (e *CommandNotAllowedError) Unwrap() error { return ErrCommandNotAllowed }

// BlockedPathError — путь попадает под blocked_paths.
type BlockedPathError struct {
	Path    string // разрешённый абсолютный путь
	Pattern string // сработавший паттерн из blocked_paths
}

func (e *BlockedPathError) Error() string {
	return fmt.Sprintf("agent: путь %q заблокирован политикой (blocked_paths: %q)", e.Path, e.Pattern)
}

// Unwrap — для errors.Is(err, ErrBlockedPath).
func (e *BlockedPathError) Unwrap() error { return ErrBlockedPath }

// FileTooLargeError — данные превысили лимит размера файла.
type FileTooLargeError struct {
	Size  int64 // фактический размер
	Limit int64 // настроенный лимит (max_file_size)
}

func (e *FileTooLargeError) Error() string {
	return fmt.Sprintf("agent: файл %d байт превышает лимит %d байт", e.Size, e.Limit)
}

// Unwrap — для errors.Is(err, ErrFileTooLarge).
func (e *FileTooLargeError) Unwrap() error { return ErrFileTooLarge }

// SymlinkEscapeError — символьная ссылка выводит за пределы рабочей директории.
type SymlinkEscapeError struct {
	Path string // исходный путь с симлинком
}

func (e *SymlinkEscapeError) Error() string {
	return fmt.Sprintf("agent: путь %q выходит за пределы рабочей директории через символьную ссылку", e.Path)
}

// Unwrap — для errors.Is(err, ErrSymlinkEscape).
func (e *SymlinkEscapeError) Unwrap() error { return ErrSymlinkEscape }

// UsageLimitError — исчерпан лимит токенов/стоимости сессии (AGENT-SEC-07).
type UsageLimitError struct {
	Tokens int // использовано токенов
	Limit  int // настроенный лимит токенов
}

func (e *UsageLimitError) Error() string {
	return fmt.Sprintf("agent: лимит сессии исчерпан (%d токенов при лимите %d)", e.Tokens, e.Limit)
}

// Unwrap — для errors.Is(err, ErrUsageLimitReached).
func (e *UsageLimitError) Unwrap() error { return ErrUsageLimitReached }