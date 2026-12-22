// Тестовые фейки для integration-тестов API (api_test.go):
//   - apiFakeShell — shell.ErrorShellRunner с режимами «echo» (строки
//     и немедленное завершение) и «block» (ожидание отмены контекста);
//   - apiFailingValidator — StageValidator, всегда возвращающий
//     StagePassed == false (проверка 422 на утверждении этапа).
package web

import (
	"context"

	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/shell"
)

// apiFakeShell — фейковый раннер сборки.
type apiFakeShell struct {
	mode  string // "echo" | "block"
	lines []string
	ctxCh chan context.Context // сюда кладётся контекст StreamEx (буфер 1)
}

func (f *apiFakeShell) Run(_ context.Context, _, _ string) (*shell.ShellResult, error) {
	return &shell.ShellResult{}, nil
}

func (f *apiFakeShell) Stream(ctx context.Context, cmd, dir string) (<-chan string, <-chan string, error) {
	stdout, stderr, done, err := f.StreamEx(ctx, cmd, dir)
	if err != nil {
		return nil, nil, err
	}
	go func() {
		for range stdout {
		}
		for range stderr {
		}
		<-done
	}()
	return stdout, stderr, nil
}

// StreamEx запускает «команду»: в режиме echo отдаёт строки и nil-ошибку,
// в режиме block ждёт отмены контекста и возвращает ctx.Err().
func (f *apiFakeShell) StreamEx(ctx context.Context, _, _ string) (<-chan string, <-chan string, <-chan error, error) {
	stdout := make(chan string)
	stderr := make(chan string)
	done := make(chan error, 1)
	if f.ctxCh != nil {
		select {
		case f.ctxCh <- ctx:
		default:
		}
	}
	go func() {
		switch f.mode {
		case "block":
			<-ctx.Done()
			close(stdout)
			close(stderr)
			done <- ctx.Err()
		default: // echo
			for _, l := range f.lines {
				select {
				case stdout <- l:
				case <-ctx.Done():
					close(stdout)
					close(stderr)
					done <- ctx.Err()
					return
				}
			}
			close(stdout)
			close(stderr)
			done <- nil
		}
	}()
	return stdout, stderr, done, nil
}

// apiFailingValidator — ИИ-валидатор этапов: этап всегда «не пройден».
type apiFailingValidator struct{}

func (apiFailingValidator) ValidateStage(_ context.Context, _ domain.Stage, _, _ string) (*domain.StageValidationResult, error) {
	return &domain.StageValidationResult{StagePassed: false}, nil
}
