package tools

import (
	"context"
	"encoding/json"
	"log/slog"

	"github.com/mvtataurov-tech/workplace/internal/app/agent"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// argStringSlice извлекает необязательный массив строк ([]any из JSON
// или []string). Не-строковые элементы → ok == false.
func argStringSlice(args map[string]any, key string) ([]string, bool) {
	v, ok := args[key]
	if !ok || v == nil {
		return nil, false
	}
	switch list := v.(type) {
	case []string:
		return list, true
	case []any:
		out := make([]string, 0, len(list))
		for _, item := range list {
			s, ok := item.(string)
			if !ok {
				return nil, false
			}
			out = append(out, s)
		}
		return out, true
	}
	return nil, false
}

// truncateText обрезает текст до limit байт с пометкой усечения.
func truncateText(s string, limit int) (string, bool) {
	if len(s) <= limit {
		return s, false
	}
	return s[:limit] + "\n[output truncated]", true
}

// redactedArgsJSON сериализует аргументы инструмента в JSON с маскировкой
// секретов (llm.RedactSecrets) — для безопасного логирования (AGENT-SEC-01).
func redactedArgsJSON(args map[string]any) string {
	b, err := json.Marshal(args)
	if err != nil {
		return "{}"
	}
	return llm.RedactSecrets(string(b))
}

// --- Логирование инструментов -------------------------------------------------

// LoggingTool — обёртка инструмента: логирует каждый вызов с маскировкой
// аргументов и результат (AGENT-SEC-01). Ядро агента логирует шаги само,
// но обёртка полезна, когда инструменты вызываются напрямую (UI, тесты).
type LoggingTool struct {
	inner  agent.Tool
	logger *slog.Logger
}

// WithLogging оборачивает инструмент в логирование; logger == nil —
// возвращается исходный инструмент без изменений.
func WithLogging(tool agent.Tool, logger *slog.Logger) agent.Tool {
	if tool == nil || logger == nil {
		return tool
	}
	return &LoggingTool{inner: tool, logger: logger}
}

// Name — имя внутреннего инструмента.
func (t *LoggingTool) Name() string { return t.inner.Name() }

// Description — описание внутреннего инструмента.
func (t *LoggingTool) Description() string { return t.inner.Description() }

// Parameters — схема параметров внутреннего инструмента.
func (t *LoggingTool) Parameters() agent.Schema { return t.inner.Parameters() }

// Execute логирует вызов и делегирует внутреннему инструменту.
func (t *LoggingTool) Execute(ctx context.Context, args map[string]any) (*agent.ToolResult, error) {
	t.logger.Debug("tool call",
		"tool", t.inner.Name(),
		"args", redactedArgsJSON(args))

	res, err := t.inner.Execute(ctx, args)

	attrs := []any{"tool", t.inner.Name()}
	if err != nil {
		t.logger.Error("tool execution failed",
			append(attrs, "error", err.Error())...)
	} else {
		isErr := false
		outputLen := 0
		if res != nil {
			isErr = res.IsError
			outputLen = len(res.Output)
		}
		t.logger.Debug("tool result",
			append(attrs, "is_error", isErr, "output_bytes", outputLen)...)
	}
	return res, err
}
