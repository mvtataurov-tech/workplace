// Package mcp — MCP-совместимый адаптер к внешним системам (Jira,
// Confluence). Полный протокол MCP (stdio/SSE) не реализуется: поверх REST API
// используются те же понятия — ресурсы (чтение данных) и инструменты
// (действия). Это позволит в будущем подключить настоящие MCP-серверы,
// не меняя вызывающий код.
package mcp

import (
	"context"
	"errors"
	"fmt"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// Классифицированные ошибки внешних систем (проверяются через errors.Is).
var (
	// ErrUnauthorized — отказ в доступе (HTTP 401/403): неверный токен или права.
	ErrUnauthorized = errors.New("mcp: нет доступа (проверьте токен и права)")
	// ErrNotFound — объект не найден (HTTP 404).
	ErrNotFound = errors.New("mcp: объект не найден")
	// ErrUnsupported — операция не поддерживается этой системой.
	ErrUnsupported = errors.New("mcp: операция не поддерживается")
)

// APIError — ответ внешней системы с ошибкой. Текст не содержит секретов.
type APIError struct {
	System string // имя клиента (jira, confluence)
	Status int    // HTTP-статус
	Body   string // начало тела ответа
}

func (e *APIError) Error() string {
	msg := fmt.Sprintf("mcp: %s: HTTP %d", e.System, e.Status)
	if e.Body != "" {
		msg += ": " + e.Body
	}
	return msg
}

// Is связывает HTTP-статусы с классифицированными ошибками.
func (e *APIError) Is(target error) bool {
	switch target {
	case ErrUnauthorized:
		return e.Status == 401 || e.Status == 403
	case ErrNotFound:
		return e.Status == 404
	}
	return false
}

// ResourceProvider отвечает за получение данных (Read).
type ResourceProvider interface {
	// GetDocument возвращает документ по ID во внешней системе.
	GetDocument(ctx context.Context, docID string) (*domain.ExternalDocument, error)
	// SearchDocuments ищет документы по тексту.
	SearchDocuments(ctx context.Context, query string) ([]domain.ExternalDocument, error)
}

// ToolProvider отвечает за выполнение действий (Write/Action).
type ToolProvider interface {
	// CreateTask создаёт задачу; в результате заполнены ID и URL.
	CreateTask(ctx context.Context, task domain.ExternalTask) (*domain.ExternalTask, error)
	// UpdateTaskStatus переводит задачу в статус newStatus.
	UpdateTaskStatus(ctx context.Context, taskID string, newStatus string) error
}

// MCPClient объединяет чтение и действия.
type MCPClient interface {
	ResourceProvider
	ToolProvider
	Name() string
}
