// Package memory реализует систему памяти AI-агента (AGENT-MEM-01…07):
// краткосрочную память текущей сессии с суммаризацией, долгосрочную память
// между сессиями (файловая и векторная), суммаризатор с кэшем и утилиты
// оценки контекста в токенах.
package memory

import (
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// EstimateTokens — грубая оценка числа токенов строки без токенизатора:
// ASCII-символы ≈ 4 на токен, не-ASCII (кириллица и т.п.) ≈ 2 на токен.
// Точность достаточна для управления лимитами контекста; пустая строка → 0,
// непустая → минимум 1.
func EstimateTokens(s string) int {
	ascii, other := 0, 0
	for _, r := range s {
		if r < 0x80 {
			ascii++
		} else {
			other++
		}
	}
	t := ascii/4 + other/2
	if t == 0 && len(s) > 0 {
		t = 1
	}
	return t
}

// CountTokens — суммарная оценка токенов списка сообщений с небольшим
// накладным расходом (~4 токена) на служебные поля каждого сообщения.
func CountTokens(msgs []llm.Message) int {
	total := 0
	for _, m := range msgs {
		total += EstimateTokens(m.Content) + 4
	}
	return total
}

// TruncateTokens обрезает строку до max токенов (приблизительно, по rune-границе)
// и помечает усечение символом «…». Строки короче лимита возвращаются как есть.
func TruncateTokens(s string, max int) string {
	if max <= 0 || EstimateTokens(s) <= max {
		return s
	}
	var cost float64
	runes := []rune(s)
	for i, r := range runes {
		if r < 0x80 {
			cost += 0.25
		} else {
			cost += 0.5
		}
		if cost > float64(max) {
			return string(runes[:i]) + "…"
		}
	}
	return s
}
