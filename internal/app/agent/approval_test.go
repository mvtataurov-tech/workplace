package agent

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// --- AGENT-SEC-03: подтверждение операций ---------------------------------------

func TestApprovalCallback_AutoApprove(t *testing.T) {
	pol := DefaultSecurityPolicy() // auto_approve_risk = moderate
	calls := 0
	ap := NewApprover(pol, func(ctx context.Context, req ApprovalRequest) (bool, error) {
		calls++
		return true, nil
	})

	for _, risk := range []OperationRisk{RiskSafe, RiskModerate} {
		ok, by, err := ap.Request(context.Background(), ApprovalRequest{
			ToolName: "file_write", Risk: risk,
		})
		require.NoError(t, err)
		assert.True(t, ok)
		assert.Equal(t, "auto", by)
	}
	// Callback не вызывался ни разу.
	assert.Zero(t, calls)
}

func TestApprovalCallback_UserApprove(t *testing.T) {
	var got ApprovalRequest
	ap := NewApprover(DefaultSecurityPolicy(), func(ctx context.Context, req ApprovalRequest) (bool, error) {
		got = req
		return true, nil
	})

	ok, by, err := ap.Request(context.Background(), ApprovalRequest{
		ToolName: "shell_exec",
		Risk:     RiskHigh,
		Args:     map[string]any{"command": "go test ./..."},
	})
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, "user", by)
	assert.Equal(t, "shell_exec", got.ToolName)
	assert.Equal(t, RiskHigh, got.Risk)
}

func TestApprovalCallback_UserReject(t *testing.T) {
	ap := NewApprover(DefaultSecurityPolicy(), func(ctx context.Context, req ApprovalRequest) (bool, error) {
		return false, nil // пользователь нажал Reject
	})

	ok, by, err := ap.Request(context.Background(), ApprovalRequest{
		ToolName: "shell_exec", Risk: RiskCritical,
	})
	require.NoError(t, err)
	assert.False(t, ok)
	assert.Equal(t, "user", by) // отклонение — не ошибка
}

func TestApprovalCallback_Timeout(t *testing.T) {
	ap := NewApprover(DefaultSecurityPolicy(), func(ctx context.Context, req ApprovalRequest) (bool, error) {
		<-ctx.Done() // пользователь молчит до таймаута
		return false, ctx.Err()
	})
	ap.SetTimeout(30 * time.Millisecond)
	assert.Equal(t, 30*time.Millisecond, ap.Timeout())

	start := time.Now()
	_, _, err := ap.Request(context.Background(), ApprovalRequest{
		ToolName: "shell_exec", Risk: RiskCritical,
	})
	require.ErrorIs(t, err, ErrApprovalTimeout)
	assert.GreaterOrEqual(t, time.Since(start), 25*time.Millisecond)

	var ate *ApprovalTimeoutError
	require.True(t, errors.As(err, &ate))
	assert.Equal(t, "shell_exec", ate.ToolName)
}

func TestApprovalCallback_TimeoutSilentCancel(t *testing.T) {
	// Callback корректно вернул (false, nil) по отмене контекста — это таймаут.
	ap := NewApprover(DefaultSecurityPolicy(), func(ctx context.Context, req ApprovalRequest) (bool, error) {
		<-ctx.Done()
		return false, nil
	})
	ap.SetTimeout(20 * time.Millisecond)

	_, _, err := ap.Request(context.Background(), ApprovalRequest{
		ToolName: "mcp_call", Risk: RiskCritical,
	})
	require.ErrorIs(t, err, ErrApprovalTimeout)
}

func TestApprovalCallback_FailClosedWithoutUI(t *testing.T) {
	// Нет callback и риск выше автоподтверждения → отклонение (fail-closed).
	ap := NewApprover(DefaultSecurityPolicy(), nil)

	ok, _, err := ap.Request(context.Background(), ApprovalRequest{
		ToolName: "shell_exec", Risk: RiskHigh,
	})
	assert.False(t, ok)
	require.ErrorIs(t, err, ErrApprovalRejected)
	var are *ApprovalRejectedError
	require.True(t, errors.As(err, &are))
	assert.Equal(t, "shell_exec", are.ToolName)

	// Риск в пределах автоподтверждения — по-прежнему auto.
	ok, by, err := ap.Request(context.Background(), ApprovalRequest{
		ToolName: "file_write", Risk: RiskModerate,
	})
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, "auto", by)
}

func TestApprovalCallback_CallbackError(t *testing.T) {
	ap := NewApprover(DefaultSecurityPolicy(), func(ctx context.Context, req ApprovalRequest) (bool, error) {
		return false, errors.New("ui: сокет закрыт")
	})

	_, _, err := ap.Request(context.Background(), ApprovalRequest{
		ToolName: "shell_exec", Risk: RiskHigh,
	})
	require.Error(t, err)
	assert.NotErrorIs(t, err, ErrApprovalTimeout)
	assert.Contains(t, err.Error(), "ui: сокет закрыт")
}

// TestApprovalExplicitSafeThreshold — режим «Сталкер»: явно заданный
// RiskSafe переживает нормализацию (чтение — авто, запись — с запросом).
func TestApprovalExplicitSafeThreshold(t *testing.T) {
	pol := DefaultSecurityPolicy().WithAutoApproveRisk(RiskSafe)
	assert.Equal(t, RiskSafe, pol.withDefaults().AutoApproveRisk)

	var asked []string
	ap := NewApprover(pol, func(ctx context.Context, req ApprovalRequest) (bool, error) {
		asked = append(asked, req.ToolName)
		return true, nil
	})

	// Чтение — автоподтверждение, callback не вызывается.
	ok, by, err := ap.Request(context.Background(), ApprovalRequest{ToolName: "file_read", Risk: RiskSafe})
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, "auto", by)

	// Запись и shell — запрос подтверждения.
	for _, tool := range []string{"file_write", "shell_exec"} {
		ok, by, err = ap.Request(context.Background(), ApprovalRequest{ToolName: tool, Risk: DefaultToolRisk(tool)})
		require.NoError(t, err)
		assert.True(t, ok)
		assert.Equal(t, "user", by)
	}
	assert.Equal(t, []string{"file_write", "shell_exec"}, asked)

	// Нулевое значение YAML по-прежнему нормализуется в moderate.
	assert.Equal(t, RiskModerate, SecurityPolicy{}.withDefaults().AutoApproveRisk)
}
