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

// toolsChat — расширение chatCompleter поддержкой Function Calling.
// LLMClient его удовлетворяет; если провайдер не реализует ChatWithTools
// (или реестр инструментов не задан), валидатор работает обычным
// текстовым путём — обратная совместимость гарантирована.
type toolsChat interface {
	chatCompleter
	ChatWithTools(ctx context.Context, messages []llm.Message, tools []llm.Tool, opts llm.ChatOptions) (*llm.Response, error)
}

// maxToolRounds — максимум итераций цикла Tool Use: защита от диалога,
// в котором модель бесконечно вызывает инструменты.
const maxToolRounds = 5

// QwenValidator — реализация StageValidator поверх OpenAI-совместимого
// LLM (Qwen 2.5 и другие): отправляет состояние этапа с жёсткой инструкцией
// «отвечай только валидным JSON» и разбирает ответ с фолбэк-парсингом.
//
// При заданном реестре инструментов (SetTools) включает цикл Tool Use:
// модель может запросить реальную проверку кода (check_go_syntax), Go
// выполняет её и возвращает результат — галлюцинации о синтаксисе
// устраняются фактическими данными.
type QwenValidator struct {
	llm   chatCompleter
	model string            // переопределение модели; пусто — модель провайдера по умолчанию
	tools *llm.ToolRegistry // реестр инструментов Function Calling; nil — цикл отключён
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

// SetTools задаёт реестр инструментов Function Calling. Цикл Tool Use
// включается, если реестр задан И провайдер поддерживает ChatWithTools;
// иначе валидатор работает обычным текстовым путём.
func (v *QwenValidator) SetTools(r *llm.ToolRegistry) { v.tools = r }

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
	"НЕ ИСПОЛЬЗУЙ MARKDOWN (" + fence3 + "json). " +
	"НЕ ДОБАВЛЯЙ ТЕКСТ ДО ИЛИ ПОСЛЕ JSON." +
	" НИКАКИХ ПОЯСНЕНИЙ, ПРЕАМБУЛ ИЛИ ЗАКЛЮЧЕНИЙ."

// toolInstructions — блок промпта о доступных инструментах. Добавляется
// к системному промпту, когда включён цикл Tool Use.
const toolInstructions = `

ДОСТУПНЫЕ ИНСТРУМЕНТЫ (Function Calling):
- check_go_syntax(file_content string) — реально парсит Go-код через go/parser
  и возвращает "Valid" или ошибку парсера с номером строки.

ИСПОЛЬЗУЙ ИНСТРУМЕНТЫ ДЛЯ ФАКТИЧЕСКОЙ ПРОВЕРКИ. НЕ ПЫТАЙСЯ УГАДАТЬ СИНТАКСИЧЕСКИЕ ОШИБКИ САМ:
если в артефактах этапа есть Go-код — вызови check_go_syntax с его содержимым
и опирайся на фактический результат инструмента. Инструмент можно вызывать
несколько раз (разные файлы). Когда проверки завершены — ответь финальным
JSON по схеме выше, БЕЗ вызовов инструментов.`

// ValidateStage отправляет состояние этапа на оценку и разбирает строгий
// JSON-ответ (с фолбэком на markdown-обёртку и текст вокруг JSON).
//
// При включённом цикле Tool Use сначала даёт модели инструменты: она может
// запросить реальную проверку кода, результаты выполняются через реестр
// и возвращаются модели сообщениями role "tool" до финального вердикта.
func (v *QwenValidator) ValidateStage(ctx context.Context, stage domain.Stage, currentStateJSON string, requirements string) (*domain.StageValidationResult, error) {
	if v.llm == nil {
		return nil, errors.New("app: QwenValidator: LLM-провайдер не задан")
	}

	system := validationSystemPrompt
	user := fmt.Sprintf(
		"Этап: %s\n\nСостояние этапа (JSON артефактов):\n%s\n\nТребования проекта:\n%s",
		stage, currentStateJSON, orDash(requirements),
	)

	opts := llm.ChatOptions{Model: v.model} // пусто — модель из конфигурации провайдера
	// Низкая температура: валидация должна быть детерминированной.
	temp := float32(0.1)
	opts.Temperature = &temp

	// Цикл Tool Use: провайдер поддерживает Function Calling и реестр задан.
	if tc, ok := v.llm.(toolsChat); ok && v.tools != nil && len(v.tools.Tools()) > 0 {
		return v.validateWithTools(ctx, tc, stage, system+toolInstructions, user, opts)
	}

	resp, err := v.llm.Chat(ctx, []llm.Message{
		{Role: "system", Content: system},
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

// validateWithTools — цикл Tool Use (Промпт 2):
//
//  1. запрос с описанием инструментов;
//  2. если модель вернула ToolCalls — Go выполняет их через реестр
//     (executeToolSafe: ошибка и паника инструмента становятся результатом
//     для модели, а не падением приложения);
//  3. результаты уходят обратно сообщениями role "tool";
//  4. финальный ответ без ToolCalls — StageValidationResult в JSON.
func (v *QwenValidator) validateWithTools(ctx context.Context, provider toolsChat, stage domain.Stage, system, user string, opts llm.ChatOptions) (*domain.StageValidationResult, error) {
	messages := []llm.Message{
		{Role: "system", Content: system},
		{Role: "user", Content: user},
	}
	tools := v.tools.Tools()

	for round := 1; round <= maxToolRounds; round++ {
		resp, err := provider.ChatWithTools(ctx, messages, tools, opts)
		if err != nil {
			return nil, fmt.Errorf("app: запрос валидатора этапа %q (раунд %d): %w", stage, round, err)
		}

		// Финальный ответ — модель больше не вызывает инструменты.
		if len(resp.ToolCalls) == 0 {
			result, perr := parseValidationResult(resp.Content)
			if perr != nil {
				return nil, fmt.Errorf("app: ответ валидатора этапа %q (раунд %d): %w", stage, round, perr)
			}
			return result, nil
		}

		// Сообщение ассистента с вызовами + результаты инструментов.
		messages = append(messages, llm.Message{Role: "assistant", Content: resp.Content, ToolCalls: resp.ToolCalls})
		for _, call := range resp.ToolCalls {
			messages = append(messages, llm.Message{
				Role:       "tool",
				ToolCallID: call.ID,
				Content:    v.executeToolSafe(call),
			})
		}
	}

	return nil, fmt.Errorf("app: валидатор этапа %q: превышен лимит итераций инструментов (%d)", stage, maxToolRounds)
}

// executeToolSafe выполняет инструмент по вызову модели. И ошибка инструмента
// (unknown tool, аргументы), и ПАНИКА стороннего кода ToolFunc превращаются
// в строковый результат для модели: recover здесь — единственная точка
// перехвата, потому что ToolFunc приходит из внешнего реестра инструментов,
// и паника не должна ронять всё TUI-приложение.
func (v *QwenValidator) executeToolSafe(call llm.ToolCall) (out string) {
	defer func() {
		if r := recover(); r != nil {
			out = fmt.Sprintf("Паника инструмента %q: %v", call.Name, r)
		}
	}()

	res, err := v.tools.Execute(call.Name, call.Arguments)
	if err != nil {
		// Сбой инструмента (неизвестное имя, аргументы) — это
		// результат для модели, а не ошибка валидации.
		return fmt.Sprintf("Ошибка инструмента %q: %v", call.Name, err)
	}
	return res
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

// extractJSON — фолбэк-парсинг: сначала пробуем markdown-блок, затем вырезаем
// ПЕРВЫЙ сбалансированный JSON-объект: от первой «{» до закрывающей скобки,
// при которой счётчик вложенности возвращается к нулю (текст до «{» и после
// объекта отбрасываются).
//
// Подсчёт учитывает строковые литералы и escape-последовательности, поэтому:
//   - «}» внутри строкового значения не закрывает объект раньше времени;
//   - несколько объектов в ответе не склеиваются в один невалидный (старый
//     алгоритм брал последний «}» через LastIndexByte);
//   - вложенные объекты ({"a": {"b": 1}}) извлекаются корректно.
//
// Если скобки не сбалансированы — отдаём остаток от первой «{», и ошибку
// покажет json.Unmarshal.
func extractJSON(s string) string {
	if m := jsonFenceRe.FindStringSubmatch(s); m != nil {
		s = strings.TrimSpace(m[1])
	}

	start := strings.IndexByte(s, '{')
	if start < 0 {
		return s // объекта нет вовсе — разбираться будет Unmarshal
	}

	depth, inString, escaped := 0, false, false
	for i := start; i < len(s); i++ {
		c := s[i]
		switch {
		case escaped:
			escaped = false
		case c == '\\' && inString:
			escaped = true
		case c == '"':
			inString = !inString
		case inString:
			// Внутри строки любые скобки игнорируем.
		case c == '{':
			depth++
		case c == '}':
			depth--
			if depth == 0 {
				return s[start : i+1] // конец первого валидного объекта
			}
		}
	}

	return s[start:] // скобки не закрылись — best effort от первой «{»
}

// orDash — пустой текст требований заменяет прочерком.
func orDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "(не заданы)"
	}
	return s
}
