package llm

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

func TestCodePromptPerLanguage(t *testing.T) {
	tests := []struct {
		lang      domain.Language
		contains  []string
		directive string
	}{
		{domain.Go, []string{"Ты - Go разработчик", "return error", "Table-driven tests", "```go", "package main"}, "// filename:"},
		{domain.Python, []string{"Python разработчик", "PEP 8", "black", "```python", "def main()"}, "# filename:"},
		{domain.JavaScript, []string{"JavaScript разработчик", "async/await", "eslint", "```javascript", "export function"}, "// filename:"},
		{domain.TypeScript, []string{"TypeScript разработчик", "strict", "```typescript", "interface"}, "// filename:"},
		{domain.Java, []string{"Java разработчик", "Optional", "```java", "public final class"}, "// filename:"},
		{domain.Rust, []string{"Rust разработчик", "Result<T, E>", "clippy", "```rust", "pub fn"}, "// filename:"},
	}
	for _, tc := range tests {
		t.Run(string(tc.lang), func(t *testing.T) {
			p := CodePrompt(tc.lang, PromptOptions{})
			for _, want := range tc.contains {
				assert.Contains(t, p, want)
			}
			assert.Contains(t, p, tc.directive)
			assert.True(t, HasPrompt(tc.lang))
		})
	}
}

func TestCodePromptsAreLanguageSpecific(t *testing.T) {
	// Промпт одного языка не содержит инструкций другого.
	goPrompt := CodePrompt(domain.Go, PromptOptions{})
	pyPrompt := CodePrompt(domain.Python, PromptOptions{})
	assert.NotContains(t, goPrompt, "PEP 8")
	assert.NotContains(t, pyPrompt, "Table-driven")
	assert.NotContains(t, pyPrompt, "// filename:")
	assert.NotContains(t, goPrompt, "# filename:")
}

func TestCodePromptFrameworks(t *testing.T) {
	p := CodePrompt(domain.Go, PromptOptions{Framework: "gin", TestFramework: "testify"})
	assert.Contains(t, p, "фреймворк: gin")
	assert.Contains(t, p, "Тестовый фреймворк: testify")

	// Без настроек — тестовый фреймворк языка по умолчанию, фреймворк не упоминается.
	p = CodePrompt(domain.Python, PromptOptions{})
	assert.Contains(t, p, "Тестовый фреймворк: pytest")
	assert.NotContains(t, p, "Используй фреймворк")
}

func TestCodePromptUnknownLanguageFallsBack(t *testing.T) {
	assert.Equal(t, CodePrompt(domain.Go, PromptOptions{}), CodePrompt(domain.Language("cobol"), PromptOptions{}))
	assert.False(t, HasPrompt("cobol"))
}
