package agent

import (
	"bytes"
	"fmt"
	"strings"
	"text/template"
	"time"
)

// DefaultSystemPromptTemplate — шаблон системного промпта агента.
// Поддерживает подстановки {{project_name}}, {{current_date}}, {{language}}
// и {{tool_list}} (список инструментов формируется автоматически из ToolRegistry).
const DefaultSystemPromptTemplate = `Ты — AI-ассистент разработчика. Решай задачи пошагово.

## Контекст проекта
- Проект: {{project_name}}
- Текущая дата: {{current_date}}
- Язык ответов: {{language}}

## Доступные инструменты
{{tool_list}}
Также доступен встроенный инструмент attempt_completion(result) — вызови его,
когда задача полностью решена, передав итоговый ответ в аргументе result.

## Правила работы
1. Думай вслух: перед каждым шагом кратко объясняй, что и зачем делаешь.
2. Используй инструменты вместо догадок: читай файлы, ищи по коду, выполняй команды.
3. Перед опасными операциями (перезапись файлов, shell-команды, изменяющие
   состояние) запрашивай подтверждение через ask_user.
4. После каждого результата инструмента анализируй его: хватает ли информации
   или нужен следующий шаг.
5. Когда задача решена — вызови attempt_completion с аргументом result.
6. Не повторяй одинаковый вызов инструмента с теми же аргументами более двух раз подряд.`

// PromptVars — переменные для рендеринга системного промпта.
type PromptVars struct {
	ProjectName string // имя проекта (пусто → "workplace")
	CurrentDate string // дата (пусто → сегодня, YYYY-MM-DD)
	Language    string // язык ответов (пусто → "ru")
}

// RenderSystemPrompt рендерит системный промпт: если promptTmpl пуст,
// берётся DefaultSystemPromptTemplate. Список инструментов формируется
// автоматически из реестра (имя + описание каждого инструмента).
func RenderSystemPrompt(promptTmpl string, vars PromptVars, registry *ToolRegistry) (string, error) {
	if strings.TrimSpace(promptTmpl) == "" {
		promptTmpl = DefaultSystemPromptTemplate
	}
	if vars.ProjectName == "" {
		vars.ProjectName = "workplace"
	}
	if vars.Language == "" {
		vars.Language = "ru"
	}
	if vars.CurrentDate == "" {
		vars.CurrentDate = time.Now().Format("2006-01-02")
	}

	var sb strings.Builder
	for _, t := range registryTools(registry) {
		fmt.Fprintf(&sb, "- %s — %s\n", t.Name(), t.Description())
	}

	data := map[string]string{
		"project_name": vars.ProjectName,
		"current_date": vars.CurrentDate,
		"language":     vars.Language,
		"tool_list":    sb.String(),
	}

	// Голые идентификаторы {{project_name}} text/template разбирает как вызовы
	// функций — регистрируем каждую переменную как функцию-константу.
	funcs := make(template.FuncMap, len(data))
	for k, v := range data {
		funcs[k] = func() string { return v }
	}
	tmpl, err := template.New("agent-system").Option("missingkey=zero").Funcs(funcs).Parse(promptTmpl)
	if err != nil {
		return "", fmt.Errorf("agent: разбор шаблона промпта: %w", err)
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		return "", fmt.Errorf("agent: рендеринг промпта: %w", err)
	}
	return buf.String(), nil
}

// registryTools — безопасный List для nil-реестра.
func registryTools(r *ToolRegistry) []Tool {
	if r == nil {
		return nil
	}
	return r.List()
}
