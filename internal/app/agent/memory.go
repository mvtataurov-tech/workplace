package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/mvtataurov-tech/workplace/internal/app/agent/memory"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// --- Сборка контекста для LLM (AGENT-MEM-07) ---------------------------------------

// buildMessages собирает стартовый контекст запроса к LLM:
//
//  1. системный промпт (роль + правила, до SystemPromptTokens токенов);
//  2. долгосрочная память — релевантные знания «Вспомни из прошлых сессий»
//     (до LongTermTokens токенов, недавние записи выше), если подключена;
//  3. контекст проекта через deps.ProjectContext (до ProjectContextTokens);
//  4. задача пользователя (до TaskTokens).
//
// История сессии добавляется циклом Run и краткосрочной памятью отдельно.
func (a *Agent) buildMessages(ctx context.Context, task string) ([]llm.Message, error) {
	systemPrompt, err := RenderSystemPrompt(a.cfg.SystemPrompt, PromptVars{
		ProjectName: a.cfg.ProjectName,
		Language:    a.cfg.Language,
	}, a.deps.Registry)
	if err != nil {
		return nil, fmt.Errorf("agent: рендеринг системного промпта: %w", err)
	}

	memCfg := a.cfg.Memory
	messages := []llm.Message{{
		Role:    "system",
		Content: memory.TruncateTokens(systemPrompt, memCfg.SystemPromptTokens),
	}}

	// Долгосрочная память (AGENT-MEM-02/05): релевантные знания из прошлых сессий.
	if a.deps.LongTerm != nil {
		entries, serr := a.deps.LongTerm.Search(ctx, task, 10)
		switch {
		case serr != nil:
			a.deps.Logger.Warn("agent: поиск по долгосрочной памяти",
				"task", truncate(task, 200), "error", serr.Error())
		case len(entries) > 0:
			sortMemoryEntries(entries)
			block := memory.TruncateTokens(renderMemoryBlock(entries), memCfg.LongTermTokens)
			messages = append(messages, llm.Message{Role: "system", Content: block})
		}
	}

	// Контекст проекта (опциональный поставщик через AgentDeps.ProjectContext).
	if a.deps.ProjectContext != nil {
		projectCtx, perr := a.deps.ProjectContext(ctx, task)
		switch {
		case perr != nil:
			a.deps.Logger.Warn("agent: сборка контекста проекта",
				"task", truncate(task, 200), "error", perr.Error())
		case strings.TrimSpace(projectCtx) != "":
			messages = append(messages, llm.Message{
				Role:    "system",
				Content: "[Контекст проекта]\n" + memory.TruncateTokens(projectCtx, memCfg.ProjectContextTokens),
			})
		}
	}

	messages = append(messages, llm.Message{
		Role:    "user",
		Content: memory.TruncateTokens(task, memCfg.TaskTokens),
	})
	return messages, nil
}

// renderMemoryBlock — блок «Вспомни из прошлых сессий» для системного промпта.
func renderMemoryBlock(entries []memory.MemoryEntry) string {
	var sb strings.Builder
	sb.WriteString("Вспомни из прошлых сессий:\n")
	for _, e := range entries {
		fmt.Fprintf(&sb, "- [%s] %s\n", e.Key, truncate(e.Content, 500))
	}
	return sb.String()
}

// sortMemoryEntries — приоритет: недавние записи выше (при равной дате —
// более релевантные).
func sortMemoryEntries(entries []memory.MemoryEntry) {
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].CreatedAt.Equal(entries[j].CreatedAt) {
			return entries[i].Score > entries[j].Score
		}
		return entries[i].CreatedAt.After(entries[j].CreatedAt)
	})
}

// --- Автоматическое извлечение знаний (AGENT-MEM-04) ---------------------------------

// knowledgeExtractPrompt — промпт анализа завершённой сессии.
const knowledgeExtractPrompt = `Ты анализируешь завершённую сессию AI-агента и выделяешь ключевые факты о проекте, полезные в будущих сессиях: стек технологий и версии, требования к окружению, принятые решения, особенности кодовой базы, команды сборки и тестов.
Верни список фактов — по одному на строку, каждая начинается с «- ». Только факты без пояснений и вступлений. Если фактов нет — верни пустую строку.`

// extractKnowledge после успешного attempt_completion анализирует сессию и
// сохраняет ключевые факты в долгосрочную память (AGENT-MEM-04). Ошибки не
// прерывают Run: сбой извлечения логируется как warning.
func (a *Agent) extractKnowledge(ctx context.Context, messages []llm.Message) {
	if a.chatModel == nil {
		a.deps.Logger.Warn("agent: автоизвлечение знаний — провайдер LLM не поддерживает Chat")
		return
	}
	transcript := buildTranscript(messages)
	if strings.TrimSpace(transcript) == "" {
		return
	}

	resp, err := a.chatModel.Chat(ctx, []llm.Message{
		{Role: "system", Content: knowledgeExtractPrompt},
		{Role: "user", Content: transcript},
	}, llm.ChatOptions{Model: a.cfg.Model})
	if err != nil {
		a.deps.Logger.Warn("agent: извлечение знаний — вызов LLM", "error", err.Error())
		return
	}

	facts := parseFacts(resp.Content)
	stamp := time.Now().UTC().Format("20060102-150405")
	saved := 0
	for i, fact := range facts {
		key := fmt.Sprintf("auto/%s/fact-%d", stamp, i+1)
		if serr := a.deps.LongTerm.Store(key, fact, map[string]any{
			"source":     "auto_extract",
			"session_id": a.deps.SessionID,
		}); serr != nil {
			a.deps.Logger.Warn("agent: сохранение извлечённого факта",
				"key", key, "error", serr.Error())
			continue
		}
		saved++
	}
	a.deps.Logger.Info("agent: автоизвлечение знаний", "facts", saved)
}

// buildTranscript — текстовая расшифровка сессии для промпта извлечения:
// сообщения без system, каждое обрезано до 1500 символов.
func buildTranscript(messages []llm.Message) string {
	var sb strings.Builder
	for _, m := range messages {
		if m.Role == "system" {
			continue
		}
		content := truncate(m.Content, 1500)
		if content == "" && len(m.ToolCalls) > 0 {
			names := make([]string, 0, len(m.ToolCalls))
			for _, tc := range m.ToolCalls {
				names = append(names, tc.Name)
			}
			content = "[вызовы инструментов: " + strings.Join(names, ", ") + "]"
		}
		if content == "" {
			continue
		}
		fmt.Fprintf(&sb, "%s: %s\n", m.Role, content)
	}
	return sb.String()
}

// parseFacts разбирает ответ модели в список фактов: JSON-массив строк или
// объектов {"fact": ...}, иначе — построчно (строки с маркерами «- », «* »,
// «• »).
func parseFacts(content string) []string {
	s := strings.TrimSpace(content)
	if s == "" {
		return nil
	}

	if strings.HasPrefix(s, "[") {
		var raw []any
		if err := json.Unmarshal([]byte(s), &raw); err == nil {
			out := make([]string, 0, len(raw))
			for _, v := range raw {
				switch item := v.(type) {
				case string:
					if t := strings.TrimSpace(item); t != "" {
						out = append(out, t)
					}
				case map[string]any:
					if f, ok := item["fact"].(string); ok && strings.TrimSpace(f) != "" {
						out = append(out, strings.TrimSpace(f))
					}
				}
			}
			return out
		}
	}

	var out []string
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		for _, prefix := range []string{"- ", "* ", "• "} {
			line = strings.TrimPrefix(line, prefix)
		}
		if line != "" {
			out = append(out, line)
		}
	}
	return out
}

// --- Суммаризация вывода инструментов (AGENT-MEM-06) ----------------------------------

// toolOutputNoSummarize — инструменты-исключения: их вывод содержит код и
// не суммаризируется, а только усечается до жёсткого потолка.
var toolOutputNoSummarize = map[string]bool{
	"file_read":     true,
	"artifact_read": true,
}

// maybeSummarizeToolOutput сжимает длинный вывод инструмента через LLM, если
// он превысил ThresholdTokens (кэш — по хэшу вывода внутри Summarizer).
// Исключения (file_read/artifact_read) только усечаются. Ошибка суммаризации
// не фатальна: в контекст уходит исходный вывод.
func (a *Agent) maybeSummarizeToolOutput(ctx context.Context, toolName string, tr *ToolResult) *ToolResult {
	cfg := a.cfg.Memory.ToolOutputSummarize
	if !cfg.Enabled || tr == nil || tr.IsError || a.summarizer == nil {
		return tr
	}

	// Исключения: код не суммаризируем — только усечение до жёсткого потолка.
	if toolOutputNoSummarize[toolName] {
		hardCap := cfg.ThresholdTokens * 4
		if memory.EstimateTokens(tr.Output) > hardCap {
			tr.Output = memory.TruncateTokens(tr.Output, hardCap) + " [обрезано: вывод инструмента]"
		}
		return tr
	}

	if memory.EstimateTokens(tr.Output) <= cfg.ThresholdTokens {
		return tr
	}

	summary, err := a.summarizer.Summarize(ctx, memory.ToolOutputSummarizePrompt, tr.Output)
	if err != nil {
		a.deps.Logger.Warn("agent: суммаризация вывода инструмента",
			"tool", toolName, "error", err.Error())
		return tr
	}
	a.deps.Logger.Info("agent: вывод инструмента суммаризирован",
		"tool", toolName,
		"before_tokens", memory.EstimateTokens(tr.Output),
		"after_tokens", memory.EstimateTokens(summary))
	tr.Output = "[Суммаризация вывода " + toolName + "]\n" + summary
	return tr
}