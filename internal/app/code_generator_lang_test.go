package app

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// fakeValidator запоминает вызовы и возвращает заготовленный отчёт.
type fakeValidator struct {
	calls  int
	lang   domain.Language
	dir    string
	files  []string
	report ValidationReport
}

func (f *fakeValidator) Validate(_ context.Context, lang domain.Language, dir string, files []string) ValidationReport {
	f.calls++
	f.lang, f.dir, f.files = lang, dir, files
	return f.report
}

const pythonResponse = "Вот реализация:\n\n" +
	"```python\n# filename: main.py\ndef main() -> None:\n    print(\"hello\")\n\n\nif __name__ == \"__main__\":\n    main()\n```\n\n" +
	"И тесты:\n\n" +
	"```python\n# filename: tests/test_main.py\nfrom main import main\n\n\ndef test_main():\n    main()\n```\n\n" +
	"Установка:\n\n```bash\npip install pytest\n```\n"

func TestCodeGeneratorForPython(t *testing.T) {
	store := newStoryStore()
	mockLLM := &mockCodeLLM{response: pythonResponse}
	mockGit := &mockGit{}
	config := ProjectConfig{Language: domain.Python}

	generator := NewCodeGenerator(mockLLM, store, mockGit, config)
	outDir := t.TempDir()
	generator.SetOutputDir(outDir)
	validator := &fakeValidator{}
	generator.SetValidator(validator)

	err := generator.GenerateCode("story_001")
	assert.NoError(t, err)

	// Сгенерирован Python-код; директива «# filename:» не попала в тело.
	mainData, err := os.ReadFile(filepath.Join(outDir, "main.py"))
	require.NoError(t, err)
	assert.Contains(t, string(mainData), "def main()")
	assert.NotContains(t, string(mainData), "filename:")
	_, err = os.ReadFile(filepath.Join(outDir, "tests", "test_main.py"))
	require.NoError(t, err)

	// Блок bash без имени файла — пояснение, а не файл проекта.
	entries, err := os.ReadDir(outDir)
	require.NoError(t, err)
	assert.Len(t, entries, 2) // main.py и tests/

	// В LLM ушёл Python-промпт, а не Go.
	last := mockLLM.lastMessages[len(mockLLM.lastMessages)-1].Content
	assert.Contains(t, last, "Python разработчик")
	assert.Contains(t, last, "# filename:")
	assert.NotContains(t, last, "Go разработчик")

	// Коммит и проверка кода выполнены.
	require.Len(t, mockGit.commits, 1)
	assert.ElementsMatch(t, []string{"main.py", "tests/test_main.py"}, mockGit.files[0])
	assert.Equal(t, 1, validator.calls)
	assert.Equal(t, domain.Python, validator.lang)
	assert.Equal(t, outDir, validator.dir)
	assert.ElementsMatch(t, []string{"main.py", "tests/test_main.py"}, validator.files)
}

func TestCodeGeneratorDefaultsToGo(t *testing.T) {
	mockLLM := &mockCodeLLM{response: codeResponse}
	generator := NewCodeGenerator(mockLLM, newStoryStore(), &mockGit{})
	generator.SetValidator(nil)
	generator.SetOutputDir(t.TempDir())

	assert.Equal(t, domain.Go, generator.Config().Language)
	require.NoError(t, generator.GenerateCode("story_001"))
	last := mockLLM.lastMessages[len(mockLLM.lastMessages)-1].Content
	assert.Contains(t, last, "Go разработчик")
}

func TestCodeGeneratorPromptUsesFrameworks(t *testing.T) {
	mockLLM := &mockCodeLLM{response: codeResponse}
	cfg := ProjectConfig{Language: domain.Go, Framework: "gin", TestFramework: "testify"}
	generator := NewCodeGenerator(mockLLM, newStoryStore(), &mockGit{}, cfg)
	generator.SetValidator(nil)
	generator.SetOutputDir(t.TempDir())

	require.NoError(t, generator.GenerateCode("story_001"))
	last := mockLLM.lastMessages[len(mockLLM.lastMessages)-1].Content
	assert.Contains(t, last, "фреймворк: gin")
	assert.Contains(t, last, "Тестовый фреймворк: testify")
}

func TestCodeGeneratorLintFailureIsReportedNotFatal(t *testing.T) {
	mockGit := &mockGit{}
	generator := NewCodeGenerator(&mockCodeLLM{response: pythonResponse}, newStoryStore(), mockGit,
		ProjectConfig{Language: domain.Python})
	generator.SetOutputDir(t.TempDir())
	generator.SetValidator(&fakeValidator{report: ValidationReport{
		Language: domain.Python,
		Steps:    []StepResult{{Name: "flake8", Status: StepFailed, Output: "F401"}},
	}})

	require.NoError(t, generator.GenerateCode("story_001"))
	assert.True(t, generator.LastReport().Failed())
	assert.Len(t, mockGit.commits, 1) // код закоммичен несмотря на замечания
}

func TestCodeGeneratorSkipValidation(t *testing.T) {
	validator := &fakeValidator{}
	generator := NewCodeGenerator(&mockCodeLLM{response: pythonResponse}, newStoryStore(), &mockGit{},
		ProjectConfig{Language: domain.Python, SkipValidation: true})
	generator.SetOutputDir(t.TempDir())
	generator.SetValidator(validator)

	require.NoError(t, generator.GenerateCode("story_001"))
	assert.Zero(t, validator.calls)
	assert.Empty(t, generator.LastReport().Steps)
}

func TestCodeGeneratorContextUsesLanguageSources(t *testing.T) {
	src := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(src, "app.py"), []byte("PY_MARKER = 1\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(src, "main.go"), []byte("package GO_MARKER\n"), 0o644))

	mockLLM := &mockCodeLLM{response: pythonResponse}
	generator := NewCodeGenerator(mockLLM, newStoryStore(), &mockGit{}, ProjectConfig{Language: domain.Python})
	generator.SetValidator(nil)
	generator.SetOutputDir(t.TempDir())
	generator.SetSourceDir(src)
	require.NoError(t, generator.GenerateCode("story_001"))

	var all string
	for _, m := range mockLLM.lastMessages {
		all += m.Content
	}
	assert.Contains(t, all, "PY_MARKER")
	assert.NotContains(t, all, "GO_MARKER")
}

func TestParseCodeBlocksMultiLanguage(t *testing.T) {
	tests := []struct {
		name     string
		response string
		lang     domain.Language
		want     []GeneratedFile
	}{
		{"python с # filename", "```python\n# filename: a.py\nx = 1\n```", domain.Python,
			[]GeneratedFile{{"a.py", "x = 1\n"}}},
		{"typescript", "```ts\n// filename: src/a.ts\nexport const a = 1;\n```", domain.TypeScript,
			[]GeneratedFile{{"src/a.ts", "export const a = 1;\n"}}},
		{"rust", "```rust\n// filename: src/lib.rs\npub fn f() {}\n```", domain.Rust,
			[]GeneratedFile{{"src/lib.rs", "pub fn f() {}\n"}}},
		{"java", "```java\n// filename: A.java\nclass A {}\n```", domain.Java,
			[]GeneratedFile{{"A.java", "class A {}\n"}}},
		{"блок-комментарий", "```js\n/* filename: a.js */\nlet a;\n```", domain.JavaScript,
			[]GeneratedFile{{"a.js", "let a;\n"}}},
		{"без имени — расширение языка проекта", "```\nx = 1\n```", domain.Python,
			[]GeneratedFile{{"generated_1.py", "x = 1\n"}}},
		{"без имени — расширение по тегу", "```rust\nfn main() {}\n```", domain.Go,
			[]GeneratedFile{{"generated_1.rs", "fn main() {}\n"}}},
		{"посторонние блоки пропускаются", "```bash\nnpm i\n```\n```json\n{}\n```\n```js\n// filename: a.js\nlet a;\n```", domain.JavaScript,
			[]GeneratedFile{{"a.js", "let a;\n"}}},
		{"json с именем файла сохраняется", "```json\n// filename: package.json\n{}\n```", domain.JavaScript,
			[]GeneratedFile{{"package.json", "{}\n"}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseCodeBlocksFor(tc.response, tc.lang)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestParseCodeBlocksOnlyForeignBlocks(t *testing.T) {
	_, err := parseCodeBlocksFor("```bash\nls\n```", domain.Go)
	require.Error(t, err)
}

func TestCodeGeneratorRejectsTraversalInAnyLanguage(t *testing.T) {
	resp := "```python\n# filename: ../evil.py\nx = 1\n```"
	generator := NewCodeGenerator(&mockCodeLLM{response: resp}, newStoryStore(), &mockGit{}, ProjectConfig{Language: domain.Python})
	generator.SetValidator(nil)
	generator.SetOutputDir(t.TempDir())
	require.Error(t, generator.GenerateCode("story_001"))
}
