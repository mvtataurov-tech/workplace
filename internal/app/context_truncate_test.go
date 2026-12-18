// Тесты и бенчмарк усечения секций контекста (truncateParts): корректность
// бюджета при инкрементальном tokenCount и линейная сложность O(N) вместо
// прежнего пересчёта суммы длин всех частей на каждой итерации (O(N²)).
package app

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// benchParts — n секций по sizeRunes рун каждая с чередующимися приоритетами.
func benchParts(n, sizeRunes int) []contextPart {
	parts := make([]contextPart, 0, n)
	for i := 0; i < n; i++ {
		parts = append(parts, contextPart{
			title:    fmt.Sprintf("Секция %d", i),
			content:  strings.Repeat("а", sizeRunes), // кириллица: 2 байта на руну
			priority: prioritySource + i%30,
		})
	}
	return parts
}

// TestTruncatePartsBudget — после усечения сумма токенов не превышает бюджет,
// а кэш tokenCount согласован с содержимым каждой секции.
func TestTruncatePartsBudget(t *testing.T) {
	parts := benchParts(10, 500)

	got := truncateParts(parts, 2000)

	sum := 0
	for _, p := range got {
		assert.Equal(t, estimateTokens(p.title)+estimateTokens(p.content), p.tokenCount,
			"tokenCount согласован с содержимым секции")
		sum += p.tokenCount
	}
	assert.LessOrEqual(t, sum, 2000, "бюджет соблюдён")

	// Детерминизм: повторный вызов на уже усечённых частях ничего не меняет.
	before := fmt.Sprint(got)
	again := truncateParts(append([]contextPart(nil), got...), 2000)
	assert.Equal(t, before, fmt.Sprint(again))
}

// TestTruncatePartsNoOp — бюджет больше суммы: секции не трогаются.
func TestTruncatePartsNoOp(t *testing.T) {
	parts := benchParts(5, 100)

	got := truncateParts(parts, 10_000)

	for i, p := range got {
		assert.Equal(t, parts[i].content, p.content)
		assert.Equal(t, estimateTokens(p.title)+estimateTokens(p.content), p.tokenCount)
	}
}

// BenchmarkTruncateParts — подтверждение O(N): при фиксированном размере
// секций время растёт линейно с их числом. Суббенчмарки parts=50/200/800:
// восьмикратный рост N даёт примерно восьмикратный рост времени, а не
// шестидесятикратный (как у старой реализации с total() на каждой итерации).
func BenchmarkTruncateParts(b *testing.B) {
	const sizeRunes = 1000

	for _, n := range []int{50, 200, 800} {
		n := n
		b.Run(fmt.Sprintf("parts=%d", n), func(b *testing.B) {
			tmpl := benchParts(n, sizeRunes)
			maxTokens := n * sizeRunes / 4 // жёсткий бюджет: усечение точно сработает

			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				// Копия шаблона: truncateParts мутирует срез, а строки
				// содержимого общие (неизменяемые) — копирование дешёвое.
				parts := append([]contextPart(nil), tmpl...)
				truncateParts(parts, maxTokens)
			}
		})
	}
}
