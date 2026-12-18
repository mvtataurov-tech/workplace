// Тест эквивалентности оптимизированного truncateParts наивной эталонной
// реализации (total() пересчитывается по всем частям на каждой итерации,
// выбор секции — полным сканом): вывод должен совпадать поле за полем на
// разных наборах секций и бюджетах. Это защищает кэш tokenCount и кэш
// выбранной секции от расхождения с прежним поведением.
package app

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
)

// refTruncateParts — наивная эталонная реализация (до оптимизаций):
// сумма длин всех частей пересчитывается на каждой итерации, секция с
// наименьшим приоритетом ищется полным сканом.
func refTruncateParts(parts []contextPart, maxTokens int) []contextPart {
	if maxTokens <= 0 {
		return parts
	}
	total := func() int {
		sum := 0
		for _, p := range parts {
			sum += estimateTokens(p.title) + estimateTokens(p.content)
		}
		return sum
	}
	for total() > maxTokens {
		idx, minPriority := -1, 0
		for i := range parts {
			if strings.TrimSpace(parts[i].content) == "" {
				continue
			}
			if idx == -1 || parts[i].priority < minPriority {
				idx, minPriority = i, parts[i].priority
			}
		}
		if idx == -1 {
			break
		}
		runes := []rune(strings.TrimSuffix(parts[idx].content, truncMarker))
		if len(runes) <= 2*utf8.RuneCountInString(truncMarker) {
			parts[idx].content = ""
			continue
		}
		parts[idx].content = string(runes[:len(runes)/2]) + truncMarker
	}
	return parts
}

// viewParts — сравниваемое представление секций (без кэша tokenCount).
func viewParts(parts []contextPart) []string {
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		out = append(out, fmt.Sprintf("%s|%d|%s", p.title, p.priority, p.content))
	}
	return out
}

// mixedParts — набор секций с разными длинами и повторяющимися
// приоритетами (проверка Tie-break'ов выбора).
func mixedParts(n int) []contextPart {
	parts := make([]contextPart, 0, n)
	for i := 0; i < n; i++ {
		parts = append(parts, contextPart{
			title:    fmt.Sprintf("Секция %d", i),
			content:  strings.Repeat("т", (i*97)%400+13),
			priority: prioritySource + (i%4)*5, // повторяющиеся приоритеты
		})
	}
	return parts
}

func TestTruncatePartsEquivalenceWithReference(t *testing.T) {
	cases := []struct {
		name   string
		n      int
		budget func(n int) int
	}{
		{"умеренное усечение", 12, func(n int) int { return n * 100 }},
		{"жёсткий бюджет", 8, func(int) int { return 200 }},
		{"бюджет почти весь выгрызается", 20, func(n int) int { return n * 5 }},
		{"всё в пустое", 10, func(int) int { return 3 }},
		{"ноль — no-op", 6, func(int) int { return 0 }},
		{"отрицательный — no-op", 6, func(int) int { return -50 }},
	}

	for _, tt := range cases {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			optimized := truncateParts(mixedParts(tt.n), tt.budget(tt.n))
			reference := refTruncateParts(mixedParts(tt.n), tt.budget(tt.n))

			assert.Equal(t, viewParts(reference), viewParts(optimized),
				"вывод совпадает с наивной реализацией")

			// Кэш tokenCount оптимизированной версии согласован.
			for i, p := range optimized {
				assert.Equal(t, estimateTokens(p.title)+estimateTokens(p.content), p.tokenCount,
					"секция %d: tokenCount согласован", i)
			}
		})
	}
}
