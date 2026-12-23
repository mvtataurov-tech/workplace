package agent

import (
	"errors"
	"fmt"
)

// Типизированные ошибки агента. Каждая — пара «sentinel + структура»:
// sentinel используется для errors.Is, структура несёт контекст и
// доступна через errors.As; цепочка сохраняется через Unwrap.
type (
	// ErrMaxIterationsReached — исчерпан лимит итераций ReAct-цикла.
	ErrMaxIterationsReached = errors.New("agent: max iterations reached")
	// ErrToolNotFound — модель вызвала инструмент, отсутствующий в реестре.
	ErrToolNotFound = errors.New("agent: tool not found")
	// ErrToolExecutionFailed — Execute инструмента вернул Go-ошибку.
	ErrToolExecutionFailed = errors.New("agent: tool execution failed")
	// ErrContextTooLarge — история сообщений превысила лимит контекста.
	ErrContextTooLarge = errors.New("agent: context too large")
	// ErrUserCancelled — пользователь отменил выполнение (или ctx отменён).
	ErrUserCancelled = errors.New("agent: cancelled by user")
	// ErrInvalidToolName — невалидное имя инструмента при регистрации.
	ErrInvalidToolName = errors.New("agent: invalid tool name")
	// ErrDuplicateTool — инструмент с таким именем уже зарегистрирован.
	ErrDuplicateTool = errors.New("agent: duplicate tool name")
)

// MaxIterationsError — исчерпан лимит итераций.
type MaxIterationsError struct {
	Iterations int // достигнутый лимит
}

func (e *MaxIterationsError) Error() string {
	return fmt.Sprintf("agent: достигнут лимит итераций (%d)", e.Iterations)
}

// Unwrap — для errors.Is(err, ErrMaxIterationsReached).
func (e *MaxIterationsError) Unwrap() error { return ErrMaxIterationsReached }

// ToolNotFoundError — инструмент не найден в реестре.
type ToolNotFoundError struct {
	Name string // имя запрошенного инструмента
}

func (e *ToolNotFoundError) Error() string {
	return fmt.Sprintf("agent: инструмент %q не найден", e.Name)
}

// Unwrap — для errors.Is(err, ErrToolNotFound).
func (e *ToolNotFoundError) Unwrap() error { return ErrToolNotFound }

// ToolExecutionError — сбой выполнения инструмента. Unwrap возвращает
// несколько ошибок: sentinel и исходную ошибку инструмента.
type ToolExecutionError struct {
	Name string // имя инструмента
	Err  error  // исходная ошибка
}

func (e *ToolExecutionError) Error() string {
	return fmt.Sprintf("agent: инструмент %q завершился с ошибкой: %v", e.Name, e.Err)
}

// Unwrap — multi-unwrap: errors.Is находит и ErrToolExecutionFailed,
// и исходную ошибку; errors.As — достаёт *ToolExecutionError.
func (e *ToolExecutionError) Unwrap() []error {
	return []error{ErrToolExecutionFailed, e.Err}
}

// ContextTooLargeError — история превысила лимит контекста.
type ContextTooLargeError struct {
	Bytes int // фактический размер истории в байтах
	Limit int // настроенный лимит
}

func (e *ContextTooLargeError) Error() string {
	return fmt.Sprintf("agent: контекст %d байт превышает лимит %d байт", e.Bytes, e.Limit)
}

// Unwrap — для errors.Is(err, ErrContextTooLarge).
func (e *ContextTooLargeError) Unwrap() error { return ErrContextTooLarge }

// UserCancelledError — отмена пользователем или через context.
type UserCancelledError struct{}

func (e *UserCancelledError) Error() string { return "agent: выполнение отменено пользователем" }

// Unwrap — для errors.Is(err, ErrUserCancelled).
func (e *UserCancelledError) Unwrap() error { return ErrUserCancelled }
