package app

import (
	"strings"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// stalkerHistoryShare — доля бюджета (за вычетом системного промпта),
// которая отводится истории чата; остаток достаётся файлам проекта.
const stalkerHistoryShare = 2

// BuildForStalkerChat собирает контекст лёгкого режима «Сталкер»:
// без stage-артефактов и обязательных историй — только последние
// сообщения чата и релевантные файлы из currentDir.
//
// Защита от prompt injection: сообщения чата (прямой ввод пользователя и
// ответы ассистента) — данные; каждое оборачивается в <user_data>…</user_data>,
// файлы проекта — в <project_files>…</project_files> (fitCode), а системный
// промпт содержит инструкцию изоляции (guardInstruction). Стоимость
// обёрток учтена в бюджете истории.
//
// Алгоритм (детерминированный):
//  1. Системный промпт вычитается из бюджета; история чата получает
//     2/3 остатка, файлы — всё, что осталось после истории.
//  2. История берётся с конца (свежие сообщения важнее); последнее
//     сообщение включается всегда, при нехватке бюджета — с обрезкой
//     (обрезка считается с вычетом стоимости обёртки <user_data>).
//     Сообщения других ролей (system) и пустые пропускаются.
//  3. Файлы ранжируются по упоминаниям в отобранной истории (затем по
//     пути) и включаются целиком или частично — как в BuildForStory.
//
// Пустая история и отсутствующая директория — не ошибка: возвращается
// только системный промпт. Итог сохраняется в ContextReport (LastReport).
func (b *ContextBuilder) BuildForStalkerChat(chatHistory []llm.Message, currentDir string) ([]llm.Message, error) {
	system := guardSystemPrompt("Ты — парный программист в лёгком режиме «Сталкер»: работаешь напрямую в чате, " +
		"без обязательных этапов и артефактов. Опирайся на историю диалога и файлы проекта, " +
		"предлагай правки и команды, объясняй решения.")
	count := b.tokenizer.Count
	avail := b.maxTokens - count(system)

	// 1. Свежие сообщения чата (с конца, в пределах доли бюджета).
	historyBudget := avail * stalkerHistoryShare / 3
	wrapOverhead := count(wrapUserData("")) // стоимость обёртки <user_data>
	var recent []llm.Message
	used := 0
	chatTruncated := false
	for i := len(chatHistory) - 1; i >= 0; i-- {
		m := chatHistory[i]
		if (m.Role != "user" && m.Role != "assistant") || strings.TrimSpace(m.Content) == "" {
			continue
		}
		// Сообщение чата — данные пользователя: контейнер <user_data>.
		wrapped := wrapUserData(m.Content)
		cost := count(wrapped)
		if used+cost > historyBudget {
			chatTruncated = true
			if len(recent) == 0 {
				// Последнее сообщение включаем всегда — хотя бы обрезанным
				// (бюджет за вычетом стоимости обёртки).
				if room := historyBudget - wrapOverhead; room > 0 {
					if cut := b.truncateToTokens(m.Content, room, textMarker); cut != "" {
						recent = append(recent, llm.Message{Role: m.Role, Content: wrapUserData(cut)})
						used = count(wrapUserData(cut))
					}
				}
			}
			break
		}
		recent = append(recent, llm.Message{Role: m.Role, Content: wrapped})
		used += cost
	}
	// Возвращаем хронологический порядок.
	for i, j := 0, len(recent)-1; i < j; i, j = i+1, j-1 {
		recent[i], recent[j] = recent[j], recent[i]
	}

	// 2. Релевантные файлы текущей директории — по тексту отобранной истории.
	var text strings.Builder
	for _, m := range recent {
		text.WriteString(m.Content)
		text.WriteByte('\n')
	}
	files := b.rankFilesIn(currentDir, text.String())
	fileMsg, fileMode, fileReports := b.fitCode(files, avail-used)

	messages := make([]llm.Message, 0, len(recent)+2)
	messages = append(messages, llm.Message{Role: "system", Content: system})
	fileTokens := 0
	if fileMsg != "" {
		messages = append(messages, llm.Message{Role: "user", Content: fileMsg})
		fileTokens = count(fileMsg)
	}
	messages = append(messages, recent...)

	chatMode := ModeFull
	switch {
	case len(recent) == 0:
		chatMode = ModeOmitted
	case chatTruncated:
		chatMode = ModeTruncated // часть истории отброшена бюджетом
	}
	b.storeReport(ContextReport{
		MaxTokens:  b.maxTokens,
		UsedTokens: count(system) + used + fileTokens,
		Sections: []SectionReport{
			{Name: "chat", Mode: chatMode, Tokens: used},
			{Name: Code.String(), Mode: fileMode, Tokens: fileTokens},
		},
		Files: fileReports,
	})
	return messages, nil
}
