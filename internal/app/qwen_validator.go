package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// chatCompleter — необходимый QwenValidator набор методов LLMProvider.
// llm.Client (OpenAI/LM Studio/Ollama) удовлетворяет его структурно; на
// моке в тестах достаточно одного метода Chat.
type chatCompleter interface {
	Chat(ctx context.Context, messages []llm.Message, opts llm.ChatOptions) (*llm.Response, error)
}

// QwenValidator — реализация StageValidator поверх OpenAI-совместимого
// LLM (Qwen и другие): отправляет состояние этапа с жёсткой инструкцией
// «отвечай только валидным JSON» и разбирает ответ с фолбэк-парсингом.
type QwenValidator struct {
	llm   chatCompleter
	model string // переопределение модели; пусто — модель провайдера по умолчанию
}

var _ StageValidator = (*QwenValidator)(nil)

// NewQwenValidator создаёт валидатор. Необязательный аргумент — имя модели.
func NewQwenValidator(provider chatCompleter, model ...string) *QwenValidator {
	v := &QwenValidator{llm: provider}
	if len(model) > 0 {
		v.model = model[0]
	}
	return v
}

// fence3 — тройная обратная кавычка для текста промпта (в raw-строковых
// литералах Go её выразить нельзя, поэтому правила собираются конкатенацией).
const fence3 = "`" + "`" + "`"

// validationSystemPrompt — системная инструкция валидатора: роль, схема
// ответа и жёсткие правила строгого JSON.
const validationSystemPrompt = `Ты — ИИ-Архитектор и Валидатор проекта Workplace (AI-driven IDE на Go).
Проект проходит этапы жизненного цикла:
Epic → Requirements → Architecture → Features → Stories → Implementation → Build.

Тебе передают состояние одного этапа (JSON артефактов) и требования проекта.
Оцени, корректно ли выполнен ТЕКУЩИЙ этап: полнота, связность с требованиями,
внутренние противоречия, готовность к следующему этапу.

ФОРМАТ ОТВЕТА — СТРОГИЙ JSON со схемой:
{
  "stage_passed": true,
  "validation_score": 87,
  "feedback_for_user": "Что исправить или похвала: 2–6 конкретных предложений.",
  "suggested_actions": [
    {"action_id": "add_acceptance_criteria", "label": "Добавить критерии приёмки"}
  ],
  "next_stage_hint": "Что будем делать на следующем этапе."
}

КРИТЕРИИ ОЦЕНКИ:
- stage_passed = true, если этап можно утверждать (рекомендуется при validation_score ≥ 70).
- validation_score — целое число 0–100.
- suggested_actions — от 1 до 3 конкретных действий; action_id — snake_case,
  label — подпись кнопки для пользователя.
- feedback_for_user пиши по-русски, конкретно, без воды.

` +
	// Жёсткие правила строгого JSON (тройные кавычки — см. fence3).
	"ТЫ ОБЯЗАН ОТВЕЧАТЬ ТОЛЬКО ВАЛИДНЫМ JSON. " +
		"НЕ ИСПОЛЬЗУЙ MARKDOWN ("+fence3+"json). " +
		"НЕ ДОБАВЛЯЙ ТЕКСТ ДО ИЛИ ПОСЛЕ JSON." +
		" НИКАКИХ ПОЯСНЕНИЙ, ПРЕАМБУЛ ИЛИ ЗАКЛЮЧЕНИЙ."

// ValidateStage отправляет состояние этапа на оценку и разбирает строгий
// JSON-ответ (с фолбэком на markdown-обёртку и текст вокруг JSON).
func (v *QwenValidator) ValidateStage(ctx context.Context, stage domain.Stage, currentStateJSON string, requirements string) (*domain.StageValidationResult, error) {
	if v.llm == nil {
		return nil, errors.New("app: QwenValidator: LLM-провайдер не задан")
	}

	user := fmt.Sprintf(
		"Этап: %s\n\nСостояние этапа (JSON артефактов):\n%s\n\nТребования проекта:\n%s",
		stage, currentStateJSON, orDash(requirements),
	)

	opts := llm.ChatOptions{Model: v.model}
	if v.model == "" {
		opts.Model = "" // пусто — модель из конфигурации провайдера
	}
	// Низкая температура: валидация должна быть детерминированной.
	temp := float32(0.1)
	opts.Temperature = &temp

	resp, err := v.llm.Chat(ctx, []llm.Message{
		{Role: "system", Content: validationSystemPrompt},
		{Role: "user", Content: user},
	}, opts)
	if err != nil {
		return nil, fmt.Errorf("app: запрос валидатора этапа %q: %w", stage, err)
	}

	result, err := parseValidationResult(resp.Content)
	if err != nil {
		return nil, fmt.Errorf("app: ответ валидатора этапа %q: %w", stage, err)
	}
	return result, nil
}

// jsonFenceRe — markdown-блок ```json ... ``` (или ``` ... ```).
var jsonFenceRe = regexp.MustCompile("(?s)" + fence3 + "(?:json)?[ \t]*\n?(.*?)" + fence3)

// parseValidationResult разбирает ответ LLM в StageValidationResult.
// Основной путь — строгий json.Unmarshal; фолбэк-парсинг (extractJSON)
// вырезает чистый JSON, если модель всё же обёрнула его в markdown или
// добавила текст до/после.
func parseValidationResult(raw string) (*domain.StageValidationResult, error) {
	candidate := extractJSON(strings.TrimSpace(raw))

	var res domain.StageValidationResult
	if err := json.Unmarshal([]byte(candidate), &res); err != nil {
		return nil, fmt.Errorf("разбор JSON-ответа валидатора: %w (начало ответа: %.120q)", err, raw)
	}

	// Нормализация оценки: модель иногда выходит за границы 0–100.
	res.ValidationScore = max(0, min(100, res.ValidationScore))
	return &res, nil
}

// extractJSON — фолбэк-парсинг: сначала пробуем markdown-блок, затем
// вырезаем внешний объект по фигурным скобкам (текст до «{» и после «}»
// отбрасывается). Если ничего не подошло — строка возвращается как есть,
// и ошибку покажет json.Unmarshal.
func extractJSON(s string) string {
	if m := jsonFenceRe.FindStringSubmatch(s); m != nil {
		s = strings.TrimSpace(m[1])
	}
	i, j := strings.IndexByte(s, '{'), strings.LastIndexByte(s, '}')
	if i >= 0 && j > i {
		return s[i : j+1]
	}
	return s
}

// orDash — пустой текст требований заменяет прочерком.
func orDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "(не заданы)"
	}
	return s
}
