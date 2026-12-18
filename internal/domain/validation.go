package domain

// StageValidationResult — строгий JSON-ответ ИИ-валидатора этапа.
// Это контракт между LLM (QwenValidator), прикладным слоем (StageManager)
// и UI (TUI/веб): вердикт + оценка + текст для пользователя + кнопки.
type StageValidationResult struct {
	// StagePassed — true, если этап выполнен корректно и можно идти дальше.
	StagePassed bool `json:"stage_passed"`

	// ValidationScore — оценка состояния этапа, 0–100.
	ValidationScore int `json:"validation_score"`

	// FeedbackForUser — текст для TUI: что исправить или похвала.
	FeedbackForUser string `json:"feedback_for_user"`

	// SuggestedActions — кнопки/подсказки для UI (1–3 конкретных действия).
	SuggestedActions []SuggestedAction `json:"suggested_actions"`

	// NextStageHint — что будем делать на следующем этапе.
	NextStageHint string `json:"next_stage_hint"`
}

// SuggestedAction — предлагаемое действие из вердикта валидатора.
type SuggestedAction struct {
	ActionID string `json:"action_id"` // машинный идентификатор (для обработчика UI)
	Label    string `json:"label"`     // человекочитаемая подпись кнопки
}
