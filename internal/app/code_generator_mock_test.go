// Тесты CodeGenerator на моках testify и фикстурах llm_responses:
// успешная генерация, разбор ответа LLM (table-driven), ошибки LLM, git и
// файловой системы, защита от path traversal, валидатор и настройки.
package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/app/mocks"
	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
	"github.com/mvtataurov-tech/workplace/internal/testutil"
)

// stubValidator запоминает вызов и возвращает заданный отчёт.
type stubValidator struct {
	report ValidationReport
	called bool
	dir    string
	files  []string
}

func (v *stubValidator) Validate(_ context.Context, _ domain.Language, dir string, files []string) ValidationReport {
	v.called, v.dir, v.files = true, dir, files
	return v.report
}

// genFixture — готовый генератор на моках; LLM отвечает содержимым
// фикстуры response (или ошибкой, если response пуст).
type genFixture struct {
	gen    *CodeGenerator
	llm    *mocks.MockLLMProvider
	git    *mocks.MockGitProvider
	outDir string
}

func newGenFixture(t *testing.T, response string, llmErr error, cfg ...ProjectConfig) *genFixture {
	t.Helper()
	story := fixtureArtifact(t, "valid_story.md")
	store := storyMocks(story, nil, nil)

	l := new(mocks.MockLLMProvider)
	if llmErr != nil {
		l.On("Chat", mock.Anything, mock.Anything, mock.Anything).Return(nil, llmErr)
	} else {
		l.On("Chat", mock.Anything, mock.Anything, mock.Anything).Return(&llm.Response{Content: response}, nil)
	}
	g := new(mocks.MockGitProvider)

	if len(cfg) == 0 {
		cfg = []ProjectConfig{{SkipValidation: true}}
	}
	gen := NewCodeGenerator(l, store, g, cfg...)
	out := t.TempDir()
	gen.SetOutputDir(out)
	return &genFixture{gen: gen, llm: l, git: g, outDir: out}
}

// ----------------------------- GenerateCode ---------------------------

// TestCodeGenerator_GenerateCode_Success — один файл: запись, коммит,
// параметры запроса к LLM.
func TestCodeGenerator_GenerateCode_Success(t *testing.T) {
	t.Parallel()
	f := newGenFixture(t, testutil.Fixture(t, "llm_responses/single_file.go.txt"), nil)
	f.gen.SetModel("test-model")
	f.gen.SetMaxTokens(2000)
	f.git.On("Commit", "feat(story_001): generated code", []string{"main.go"}).Return(nil).Once()

	require.NoError(t, f.gen.GenerateCode("story_001"))

	data, err := os.ReadFile(filepath.Join(f.outDir, "main.go"))
	require.NoError(t, err)
	assert.Equal(t, "package main\n\nfunc main() {}\n", string(data))
	f.git.AssertExpectations(t)

	// Параметры запроса: модель, тег кэша этапа историй, инструкция последней.
	call := f.llm.Calls[0]
	msgs := call.Arguments.Get(1).([]llm.Message)
	opts := call.Arguments.Get(2).(llm.ChatOptions)
	assert.Equal(t, "test-model", opts.Model)
	assert.Equal(t, []string{StageTag(domain.StageStories)}, opts.CacheTags)
	assert.Equal(t, "user", msgs[len(msgs)-1].Role)
	assert.Contains(t, msgs[len(msgs)-1].Content, "filename")
}

// TestCodeGenerator_GenerateCode_MultipleFiles — три файла из ответа
// записаны и перечислены в коммите в порядке ответа.
func TestCodeGenerator_GenerateCode_MultipleFiles(t *testing.T) {
	t.Parallel()
	f := newGenFixture(t, testutil.Fixture(t, "llm_responses/multiple_files.txt"), nil)
	f.git.On("Commit", mock.Anything, []string{"main.go", "utils.go", "utils_test.go"}).Return(nil).Once()

	require.NoError(t, f.gen.GenerateCode("story_001"))

	for _, name := range []string{"main.go", "utils.go", "utils_test.go"} {
		assert.FileExists(t, filepath.Join(f.outDir, name))
	}
	f.git.AssertExpectations(t)
}

// TestCodeGenerator_GenerateCode_Subdirectory — вложенные пути создаются.
func TestCodeGenerator_GenerateCode_Subdirectory(t *testing.T) {
	t.Parallel()
	f := newGenFixture(t, "```go\n// filename: pkg/util/helper.go\npackage util\n```", nil)
	f.git.On("Commit", mock.Anything, []string{"pkg/util/helper.go"}).Return(nil)

	require.NoError(t, f.gen.GenerateCode("story_001"))
	assert.FileExists(t, filepath.Join(f.outDir, "pkg", "util", "helper.go"))
}

// TestCodeGenerator_GenerateCode_Python — язык проекта влияет на разбор.
func TestCodeGenerator_GenerateCode_Python(t *testing.T) {
	t.Parallel()
	f := newGenFixture(t, testutil.Fixture(t, "llm_responses/python_file.txt"), nil,
		ProjectConfig{Language: domain.Python, SkipValidation: true})
	f.git.On("Commit", mock.Anything, []string{"main.py"}).Return(nil)

	require.NoError(t, f.gen.GenerateCode("story_001"))
	assert.FileExists(t, filepath.Join(f.outDir, "main.py"))
	assert.Equal(t, domain.Python, f.gen.Config().Language)
}

// TestCodeGenerator_GenerateCode_Errors — каждая ошибка пробрасывается,
// а при сбое до записи коммит не создаётся.
func TestCodeGenerator_GenerateCode_Errors(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")

	t.Run("ошибка LLM", func(t *testing.T) {
		t.Parallel()
		f := newGenFixture(t, "", boom)
		err := f.gen.GenerateCode("story_001")
		require.Error(t, err)
		assert.ErrorIs(t, err, boom)
		f.git.AssertNotCalled(t, "Commit", mock.Anything, mock.Anything)
	})

	t.Run("ответ без code block", func(t *testing.T) {
		t.Parallel()
		f := newGenFixture(t, testutil.Fixture(t, "llm_responses/no_code_blocks.txt"), nil)
		err := f.gen.GenerateCode("story_001")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "code block")
		f.git.AssertNotCalled(t, "Commit", mock.Anything, mock.Anything)
	})

	t.Run("ошибка git-коммита", func(t *testing.T) {
		t.Parallel()
		f := newGenFixture(t, testutil.Fixture(t, "llm_responses/single_file.go.txt"), nil)
		f.git.On("Commit", mock.Anything, mock.Anything).Return(boom)
		err := f.gen.GenerateCode("story_001")
		require.Error(t, err)
		assert.ErrorIs(t, err, boom)
		assert.Contains(t, err.Error(), "git commit")
	})

	t.Run("история не найдена", func(t *testing.T) {
		t.Parallel()
		store := new(mocks.MockArtifactStore)
		store.On("Load", "нет").Return(nil, errors.New("not found"))
		l, g := new(mocks.MockLLMProvider), new(mocks.MockGitProvider)
		gen := NewCodeGenerator(l, store, g, ProjectConfig{SkipValidation: true})
		require.Error(t, gen.GenerateCode("нет"))
		l.AssertNotCalled(t, "Chat", mock.Anything, mock.Anything, mock.Anything)
	})

	t.Run("небезопасное имя файла", func(t *testing.T) {
		t.Parallel()
		f := newGenFixture(t, "```go\n// filename: ../evil.go\npackage main\n```", nil)
		err := f.gen.GenerateCode("story_001")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "небезопасное")
		f.git.AssertNotCalled(t, "Commit", mock.Anything, mock.Anything)
		assert.NoFileExists(t, filepath.Join(filepath.Dir(f.outDir), "evil.go"))
	})

	t.Run("не удаётся создать директорию", func(t *testing.T) {
		t.Parallel()
		f := newGenFixture(t, "```go\n// filename: sub/a.go\npackage main\n```", nil)
		// На месте будущей поддиректории лежит обычный файл.
		require.NoError(t, os.WriteFile(filepath.Join(f.outDir, "sub"), []byte("x"), 0o644))
		err := f.gen.GenerateCode("story_001")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "директории")
	})

	t.Run("не удаётся записать файл", func(t *testing.T) {
		t.Parallel()
		f := newGenFixture(t, "```go\n// filename: a.go\npackage main\n```", nil)
		// На месте файла — каталог.
		require.NoError(t, os.Mkdir(filepath.Join(f.outDir, "a.go"), 0o755))
		err := f.gen.GenerateCode("story_001")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "запись файла")
	})

	t.Run("ошибка синхронизации кэша", func(t *testing.T) {
		t.Parallel()
		f := newGenFixture(t, testutil.Fixture(t, "llm_responses/single_file.go.txt"), nil)
		failing := new(mocks.MockArtifactStore)
		failing.On("ListByStage", mock.Anything).Return(nil, boom)
		f.gen.SetCacheSync(NewArtifactCacheSync(failing, fakeCacheSyncer{}))
		err := f.gen.GenerateCode("story_001")
		require.Error(t, err)
		assert.ErrorIs(t, err, boom)
		f.llm.AssertNotCalled(t, "Chat", mock.Anything, mock.Anything, mock.Anything)
	})
}

// fakeCacheSyncer — кэш, которому нечего инвалидировать.
type fakeCacheSyncer struct{}

func (fakeCacheSyncer) SyncDependencies([]string, map[string]string) (int, []string, error) {
	return 0, nil, nil
}

// TestCodeGenerator_Validator — валидатор получает записанные файлы,
// отчёт доступен через LastReport, замечания не блокируют коммит;
// SkipValidation и SetValidator(nil) отключают проверку.
func TestCodeGenerator_Validator(t *testing.T) {
	t.Parallel()
	response := testutil.Fixture(t, "llm_responses/single_file.go.txt")

	t.Run("отчёт сохраняется, коммит выполняется", func(t *testing.T) {
		t.Parallel()
		f := newGenFixture(t, response, nil, ProjectConfig{})
		v := &stubValidator{report: ValidationReport{Language: domain.Go,
			Steps: []StepResult{{Status: StepFailed}}}}
		f.gen.SetValidator(v)
		f.git.On("Commit", mock.Anything, mock.Anything).Return(nil).Once()

		require.NoError(t, f.gen.GenerateCode("story_001"))

		assert.True(t, v.called)
		assert.Equal(t, f.outDir, v.dir)
		assert.Equal(t, []string{"main.go"}, v.files)
		assert.True(t, f.gen.LastReport().Failed())
		f.git.AssertExpectations(t)
	})

	t.Run("SkipValidation не вызывает валидатор", func(t *testing.T) {
		t.Parallel()
		f := newGenFixture(t, response, nil, ProjectConfig{SkipValidation: true})
		v := &stubValidator{}
		f.gen.SetValidator(v)
		f.git.On("Commit", mock.Anything, mock.Anything).Return(nil)
		require.NoError(t, f.gen.GenerateCode("story_001"))
		assert.False(t, v.called)
	})

	t.Run("nil-валидатор отключает проверку", func(t *testing.T) {
		t.Parallel()
		f := newGenFixture(t, response, nil, ProjectConfig{})
		f.gen.SetValidator(nil)
		f.git.On("Commit", mock.Anything, mock.Anything).Return(nil)
		require.NoError(t, f.gen.GenerateCode("story_001"))
		assert.Empty(t, f.gen.LastReport().Steps)
	})
}

// TestCodeGenerator_Setters — настройки: пустые значения игнорируются.
func TestCodeGenerator_Setters(t *testing.T) {
	t.Parallel()
	gen := NewCodeGenerator(nil, new(mocks.MockArtifactStore), nil)
	assert.Equal(t, domain.Go, gen.Config().Language, "язык по умолчанию — Go")

	gen.SetOutputDir("")
	assert.Equal(t, ".", gen.outputDir)
	gen.SetOutputDir("out")
	assert.Equal(t, "out", gen.outputDir)

	gen.SetMaxTokens(1234)
	assert.Equal(t, 1234, gen.builder.maxTokens)
	gen.SetSourceDir("src")
	assert.Equal(t, "src", gen.builder.sourceDir)
	gen.SetModel("m")
	assert.Equal(t, "m", gen.model)
}

// ----------------------------- Разбор ответа --------------------------

// TestCodeGenerator_ParseResponse_Table — разбор ответов LLM: количество
// файлов, имена, ошибки. Включает фикстуры из testdata/llm_responses.
func TestCodeGenerator_ParseResponse_Table(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		response  string
		lang      domain.Language
		wantNames []string
		wantErr   bool
	}{
		{"один файл (фикстура)", testutil.Fixture(t, "llm_responses/single_file.go.txt"), domain.Go, []string{"main.go"}, false},
		{"несколько файлов (фикстура)", testutil.Fixture(t, "llm_responses/multiple_files.txt"), domain.Go, []string{"main.go", "utils.go", "utils_test.go"}, false},
		{"текст вокруг, bash-блок пропущен", testutil.Fixture(t, "llm_responses/with_explanation.txt"), domain.Go, []string{"main.go"}, false},
		{"синтаксически битый код всё равно разбирается", testutil.Fixture(t, "llm_responses/malformed_code.txt"), domain.Go, []string{"broken.go"}, false},
		{"Python с директивой #", testutil.Fixture(t, "llm_responses/python_file.txt"), domain.Python, []string{"main.py"}, false},
		{"нет блоков кода (фикстура)", testutil.Fixture(t, "llm_responses/no_code_blocks.txt"), domain.Go, nil, true},
		{"пустой ответ", "", domain.Go, nil, true},
		{"блок без имени получает generated_N", "```go\npackage main\n```", domain.Go, []string{"generated_1.go"}, false},
		{"блок без тега и имени — расширение языка проекта", "```\nprint(1)\n```", domain.Python, []string{"generated_1.py"}, false},
		{"тег ts определяет расширение", "```ts\nconst a = 1\n```", domain.Go, []string{"generated_1.ts"}, false},
		{"блок с посторонним тегом без имени пропускается", "```json\n{\"a\":1}\n```", domain.Go, nil, true},
		{"посторонний тег с директивой сохраняется", "```text\n// filename: notes.txt\nhi\n```", domain.Go, []string{"notes.txt"}, false},
		{"директива в /* */", "```js\n/* filename: a.js */\nlet a\n```", domain.JavaScript, []string{"a.js"}, false},
		{"директива в HTML-комментарии", "```html\n<!-- filename: i.html -->\n<p>x</p>\n```", domain.Go, []string{"i.html"}, false},
		{"директива без имени игнорируется", "```go\n// filename:\npackage main\n```", domain.Go, []string{"generated_1.go"}, false},
		{"директива позже третьей строки игнорируется", "```go\na\nb\nc\n// filename: late.go\n```", domain.Go, []string{"generated_1.go"}, false},
		{"пустой блок пропускается", "```go\n```\n```go\n// filename: a.go\npackage a\n```", domain.Go, []string{"a.go"}, false},
		{"только пустые блоки — ошибка", "```go\n\n```", domain.Go, nil, true},
		{"незакрытый блок игнорируется", "```go\n// filename: a.go\npackage a", domain.Go, nil, true},
		{"CRLF не ломает разбор", "```go\r\n// filename: a.go\r\npackage a\r\n```", domain.Go, nil, false},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			files, err := parseCodeBlocksFor(tt.response, tt.lang)
			if tt.wantErr {
				require.Error(t, err)
				assert.Empty(t, files)
				return
			}
			require.NoError(t, err)
			if tt.wantNames == nil {
				assert.NotEmpty(t, files)
				return
			}
			names := make([]string, 0, len(files))
			for _, f := range files {
				names = append(names, f.Filename)
				assert.NotEmpty(t, strings.TrimSpace(f.Content))
				assert.True(t, strings.HasSuffix(f.Content, "\n"))
			}
			assert.Equal(t, tt.wantNames, names)
		})
	}
}

// TestCodeGenerator_ParseResponse_Content — директива имени удаляется из
// тела файла, остальное содержимое сохраняется.
func TestCodeGenerator_ParseResponse_Content(t *testing.T) {
	t.Parallel()
	files, err := parseCodeBlocksFor(testutil.Fixture(t, "llm_responses/multiple_files.txt"), domain.Go)
	require.NoError(t, err)
	require.Len(t, files, 3)
	assert.NotContains(t, files[0].Content, "filename")
	assert.Contains(t, files[2].Content, "func TestHelp")
}

// TestCodeGenerator_SafeJoin_Table — защита от path traversal.
func TestCodeGenerator_SafeJoin_Table(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		file    string
		wantErr bool
	}{
		{"обычное имя", "main.go", false},
		{"вложенный путь", "a/b/c.go", false},
		{"имя с пробелами по краям", "  main.go  ", false},
		{"родительская директория", "../x.go", true},
		{"только ..", "..", true},
		{"абсолютный путь", "/etc/passwd", true},
		{"пустое имя", "", true},
		{"точка", ".", true},
		{"выход через вложенный путь", "a/../../x.go", true},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := safeJoin("/out", tt.file)
			if tt.wantErr {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.True(t, strings.HasPrefix(got, "/out"+string(filepath.Separator)))
		})
	}
}
