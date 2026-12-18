package app

import (
	"context"
	"errors"
	"fmt"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// StageValidator — ИИ-валидация состояния этапа перед переходом дальше.
// Реализация: QwenValidator (строгий JSON через LLMProvider).
//
// ValidateStage анализирует состояние этапа и возвращает строгий
// JSON-результат:
//   - currentStateJSON — компактное JSON-представление артефактов этапа;
//   - requirements — текст требований проекта (сравнение «требования ↔
//     состояние этапа»; может быть пустым).
type StageValidator interface {
	ValidateStage(ctx context.Context, stage domain.Stage, currentStateJSON string, requirements string) (*domain.StageValidationResult, error)
}

// ErrValidationFailed — sentinel-ошибка: этап не прошёл ИИ-валидацию.
// TUI перехватывает её через errors.Is и показывает FeedbackForUser из
// ValidationFailedError.Result (полный вердикт доступен через ErrorAs).
var ErrValidationFailed = errors.New("app: этап не прошёл ИИ-валидацию")

// ValidationFailedError — детальный результат непройденной валидации.
// Возвращается StageManager.Transition до любых побочных эффектов:
// статусы артефактов не меняются, git-коммита нет, этап не продвинулся.
type ValidationFailedError struct {
	Stage domain.Stage

	// Result — вердикт валидатора. Может быть nil, если валидатор вернул
	// (nil, nil) — тогда в Error() используется общее сообщение.
	Result *domain.StageValidationResult
}

// Error — сообщение с оценкой и фидбеком для пользователя.
func (e *ValidationFailedError) Error() string {
	if e.Result == nil {
		return fmt.Sprintf("app: валидация этапа %q не пройдена: вердикт валидатора пуст", e.Stage)
	}
	return fmt.Sprintf("app: валидация этапа %q не пройдена (оценка %d/100): %s",
		e.Stage, e.Result.ValidationScore, e.Result.FeedbackForUser)
}

// Unwrap — errors.Is(err, ErrValidationFailed) для перехвата в TUI.
func (e *ValidationFailedError) Unwrap() error { return ErrValidationFailed }
