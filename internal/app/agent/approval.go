// AGENT-SEC-03: подтверждение рискованных операций пользователем.
//
// Если риск операции не выше SecurityPolicy.AutoApproveRisk — автоподтверждение;
// иначе блокирующий вызов ApprovalCallback (в TUI — модальное окно, в web —
// SSE-событие approval_required + REST-ответ). Таймаут — 5 минут.
package agent

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// DefaultApprovalTimeout — сколько пользователь может подтверждать операцию.
const DefaultApprovalTimeout = 5 * time.Minute

// ApprovalRequest — запрос подтверждения одной операции агента. Передаётся в
// UI (TUI-модалка или SSE approval_required) и в аудит-лог.
type ApprovalRequest struct {
	ToolName      string         `json:"tool_name"`                // имя инструмента
	Args          map[string]any `json:"args,omitempty"`           // аргументы вызова (с маскировкой при логировании)
	Risk          OperationRisk  `json:"risk"`                     // классифицированный риск операции
	Reason        string         `json:"reason,omitempty"`         // объяснение агента, зачем это нужно
	FilesAffected []string       `json:"files_affected,omitempty"` // какие файлы будут изменены
}

// ApprovalCallback — блокирующий запрос подтверждения у пользователя.
// Возвращает (approved, error): false без ошибки — отклонение пользователем;
// ошибка — сбой UI или истечение таймаута (ctx).
type ApprovalCallback func(ctx context.Context, req ApprovalRequest) (bool, error)

// Approver — принимает решения о подтверждении операций согласно политике.
type Approver struct {
	policy   SecurityPolicy
	callback ApprovalCallback
	timeout  time.Duration
}

// NewApprover создаёт Approver с таймаутом DefaultApprovalTimeout. policy
// нормализуется значениями по умолчанию; callback может быть nil (fail-closed:
// рискованные операции без UI отклоняются).
func NewApprover(policy SecurityPolicy, callback ApprovalCallback) *Approver {
	return &Approver{
		policy:   policy.withDefaults(),
		callback: callback,
		timeout:  DefaultApprovalTimeout,
	}
}

// SetTimeout переопределяет таймаут подтверждения (используется в тестах и UI).
func (a *Approver) SetTimeout(d time.Duration) {
	if d > 0 {
		a.timeout = d
	}
}

// Timeout — текущий таймаут подтверждения.
func (a *Approver) Timeout() time.Duration { return a.timeout }

// Request выполняет операцию подтверждения:
//   - Risk <= AutoApproveRisk → автоподтверждение ("auto"), callback не вызывается;
//   - иначе блокирующий вызов callback с таймаутом a.timeout.
//
// Возвращает (approved, approvedBy, err): approvedBy — "auto" или "user".
// Отклонение пользователем — (false, "user", nil); агент превращает его в
// негативный observation. Ошибки: *ApprovalTimeoutError (таймаут), сбой callback,
// *ApprovalRejectedError (нет callback при высоком риске — fail-closed).
func (a *Approver) Request(ctx context.Context, req ApprovalRequest) (bool, string, error) {
	if req.Risk <= a.policy.AutoApproveRisk {
		return true, "auto", nil
	}
	if a.callback == nil {
		// Fail-closed: риск выше автоподтверждения, но спрашивать некого.
		return false, "", &ApprovalRejectedError{ToolName: req.ToolName}
	}

	callCtx, cancel := context.WithTimeout(ctx, a.timeout)
	defer cancel()

	ok, err := a.callback(callCtx, req)
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return false, "", &ApprovalTimeoutError{ToolName: req.ToolName, Timeout: a.timeout}
	case err != nil:
		return false, "", fmt.Errorf("agent: подтверждение %q: %w", req.ToolName, err)
	case !ok && callCtx.Err() != nil:
		// Callback корректно вернул управление по отмене — это таймаут.
		return false, "", &ApprovalTimeoutError{ToolName: req.ToolName, Timeout: a.timeout}
	case !ok:
		return false, "user", nil
	default:
		return true, "user", nil
	}
}
