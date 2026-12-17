package llm

import (
	"fmt"
	"strings"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// PromptOptions — параметры проекта, подставляемые в промпт генерации кода.
type PromptOptions struct {
	Framework     string // веб/прикладной фреймворк (gin, django, express, spring, axum), может быть пуст
	TestFramework string // тестовый фреймворк (testify, pytest, jest, junit5), может быть пуст
}

// languagePrompt — языковая часть промпта: практики, стиль и пример кода.
type languagePrompt struct {
	role      string   // «Go разработчик»
	practices []string // лучшие практики языка
	style     string   // требования к стилю кода
	fence     string   // тег fenced-блока в примерах
	example   string   // пример кода (первая строка — директива filename)
	testHint  string   // как писать тесты (подставляется тестовый фреймворк)
}

var languagePrompts = map[domain.Language]languagePrompt{
	domain.Go: {
		role: "Go разработчик",
		practices: []string{
			"Обработка ошибок через return error, ошибки оборачивай через fmt.Errorf(\"...: %w\", err)",
			"Интерфейсы для абстракций: маленькие, объявляются на стороне потребителя",
			"Table-driven tests",
			"context.Context первым параметром в операциях ввода-вывода",
			"Никаких глобальных переменных и паник в библиотечном коде",
		},
		style: "Код должен проходить gofmt и go vet; экспортируемые сущности снабжай doc-комментариями.",
		fence: "go",
		example: "// filename: main.go\npackage main\n\nimport (\n\t\"fmt\"\n\t\"os\"\n)\n\n" +
			"func run() error {\n\tfmt.Println(\"hello\")\n\treturn nil\n}\n\n" +
			"func main() {\n\tif err := run(); err != nil {\n\t\tfmt.Fprintln(os.Stderr, err)\n\t\tos.Exit(1)\n\t}\n}",
		testHint: "Тесты — в файлах *_test.go рядом с кодом, табличные, с подтестами t.Run.",
	},
	domain.Python: {
		role: "Python разработчик",
		practices: []string{
			"Следуй PEP 8 и PEP 257; аннотации типов у всех публичных функций",
			"Исключения вместо кодов возврата; не глуши исключения голым except",
			"dataclasses и pathlib вместо ручных словарей и склейки путей",
			"Контекстные менеджеры (with) для файлов и соединений",
			"Точка входа — if __name__ == \"__main__\"",
		},
		style: "Код должен проходить black и flake8 (длина строки 88); docstring у модулей, классов и функций.",
		fence: "python",
		example: "# filename: main.py\nfrom dataclasses import dataclass\n\n\n@dataclass\nclass Greeter:\n    name: str\n\n" +
			"    def greet(self) -> str:\n        return f\"Привет, {self.name}\"\n\n\n" +
			"def main() -> None:\n    print(Greeter(\"мир\").greet())\n\n\nif __name__ == \"__main__\":\n    main()",
		testHint: "Тесты — в файлах test_*.py, параметризованные, с фикстурами вместо глобального состояния.",
	},
	domain.JavaScript: {
		role: "JavaScript разработчик",
		practices: []string{
			"Современный синтаксис ES2022: const/let, стрелочные функции, async/await, деструктуризация",
			"Модули ES (import/export), без var и без глобальных переменных",
			"Строгое сравнение ===; ошибки через throw new Error с понятным сообщением",
			"Обрабатывай отклонённые промисы (try/catch вокруг await)",
			"JSDoc-комментарии у публичных функций",
		},
		style: "Код должен проходить eslint и prettier (2 пробела, одинарные кавычки, точки с запятой).",
		fence: "javascript",
		example: "// filename: src/greeter.js\n/**\n * Возвращает приветствие.\n * @param {string} name\n * @returns {string}\n */\n" +
			"export function greet(name) {\n  if (!name) {\n    throw new Error('name is required');\n  }\n  return `Привет, ${name}`;\n}",
		testHint: "Тесты — в файлах *.test.js рядом с кодом, через describe/it/expect.",
	},
	domain.TypeScript: {
		role: "TypeScript разработчик",
		practices: []string{
			"Включённый strict: никаких any, используй unknown и сужение типов",
			"interface/type для контрактов, readonly для неизменяемых данных",
			"Модули ES (import/export), async/await, const/let",
			"Ошибки через throw new Error или типизированные Result-объекты",
			"TSDoc-комментарии у публичных функций",
		},
		style: "Код должен проходить tsc --noEmit, eslint и prettier (2 пробела, одинарные кавычки, точки с запятой).",
		fence: "typescript",
		example: "// filename: src/greeter.ts\nexport interface Greeter {\n  greet(name: string): string;\n}\n\n" +
			"export class RussianGreeter implements Greeter {\n  greet(name: string): string {\n    return `Привет, ${name}`;\n  }\n}",
		testHint: "Тесты — в файлах *.test.ts рядом с кодом, через describe/it/expect.",
	},
	domain.Java: {
		role: "Java разработчик",
		practices: []string{
			"Современная Java (17+): record, var, switch-выражения, Optional вместо null",
			"Интерфейсы для абстракций, внедрение зависимостей через конструктор",
			"Проверяемые исключения только там, где вызывающий может восстановиться; не глуши исключения",
			"Неизменяемые объекты (final-поля), try-with-resources для ресурсов",
			"Один публичный класс на файл, имя файла совпадает с именем класса, пакет соответствует пути",
		},
		style: "Следуй Google Java Style (2 пробела, JavaDoc у публичных типов и методов).",
		fence: "java",
		example: "// filename: src/main/java/com/example/Greeter.java\npackage com.example;\n\n/** Формирует приветствие. */\n" +
			"public final class Greeter {\n    private final String name;\n\n    public Greeter(String name) {\n        this.name = name;\n    }\n\n" +
			"    public String greet() {\n        return \"Привет, \" + name;\n    }\n}",
		testHint: "Тесты — в src/test/java в том же пакете, с аннотациями тестового фреймворка.",
	},
	domain.Rust: {
		role: "Rust разработчик",
		practices: []string{
			"Ошибки через Result<T, E> и оператор ?; unwrap/expect — только в тестах и main",
			"Владение и заимствование вместо клонирования; избегай лишних clone",
			"Трейты для абстракций, enum для состояний, impl Display/Error для своих ошибок",
			"Итераторы вместо ручных циклов с индексами",
			"Документирующие комментарии /// у публичных элементов",
		},
		style: "Код должен проходить cargo fmt и cargo clippy без предупреждений.",
		fence: "rust",
		example: "// filename: src/lib.rs\n/// Формирует приветствие.\npub fn greet(name: &str) -> String {\n    format!(\"Привет, {name}\")\n}\n\n" +
			"#[cfg(test)]\nmod tests {\n    use super::*;\n\n    #[test]\n    fn greets() {\n        assert_eq!(greet(\"мир\"), \"Привет, мир\");\n    }\n}",
		testHint: "Модульные тесты — в mod tests с #[cfg(test)], интеграционные — в каталоге tests/.",
	},
}

// HasPrompt сообщает, есть ли у языка собственный промпт.
func HasPrompt(lang domain.Language) bool {
	_, ok := languagePrompts[lang]
	return ok
}

// CodePrompt собирает инструкцию генерации кода для языка lang:
// роль, лучшие практики, стиль, фреймворки, пример кода и формат ответа.
// Для неизвестного языка используется domain.DefaultLanguage.
func CodePrompt(lang domain.Language, opts PromptOptions) string {
	p, ok := languagePrompts[lang]
	if !ok {
		lang = domain.DefaultLanguage
		p = languagePrompts[lang]
	}
	info := lang.Info()
	comment := info.CommentStart

	var b strings.Builder
	fmt.Fprintf(&b, "Ты - %s. Пиши идиоматичный %s код. Используй следующие практики:\n", p.role, info.Name)
	for _, practice := range p.practices {
		fmt.Fprintf(&b, "- %s\n", practice)
	}
	fmt.Fprintf(&b, "\n%s\n", p.style)

	if fw := strings.TrimSpace(opts.Framework); fw != "" {
		fmt.Fprintf(&b, "Используй фреймворк: %s.\n", fw)
	}
	tf := strings.TrimSpace(opts.TestFramework)
	if tf == "" {
		tf = info.TestFramework
	}
	fmt.Fprintf(&b, "Тестовый фреймворк: %s. %s\n", tf, p.testHint)

	fmt.Fprintf(&b, "\nПример кода на %s:\n\n```%s\n%s\n```\n", info.Name, p.fence, p.example)

	b.WriteString("\nРеализуй следующую историю. Верни только код в формате:\n\n")
	fmt.Fprintf(&b, "```%s\n%s filename: <путь/к/файлу%s>\n...\n```\n\n", p.fence, comment, info.Extensions[0])
	fmt.Fprintf(&b, "Для каждого файла (включая тесты) укажи путь в первой строке блока кода: «%s filename: <путь>». "+
		"Не добавляй пояснений вне блоков кода.", comment)
	return b.String()
}
