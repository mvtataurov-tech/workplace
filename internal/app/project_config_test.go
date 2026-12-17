package app

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

func writeConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
	return path
}

func TestLoadProjectConfigFromFile(t *testing.T) {
	path := writeConfig(t, "theme: light\nlanguage: python\nframework: django\ntest_framework: pytest\n")
	cfg, err := LoadProjectConfig(path, t.TempDir())
	require.NoError(t, err)
	assert.Equal(t, ProjectConfig{Language: domain.Python, Framework: "django", TestFramework: "pytest"}, cfg)
}

func TestLoadProjectConfigSpecExample(t *testing.T) {
	path := writeConfig(t, "language: go\nframework: gin\ntest_framework: testify\n")
	cfg, err := LoadProjectConfig(path, t.TempDir())
	require.NoError(t, err)
	assert.Equal(t, domain.Go, cfg.Language)
	assert.Equal(t, "gin", cfg.Framework)
	assert.Equal(t, "testify", cfg.TestFramework)
}

func TestLoadProjectConfigAliasesAndValidateFlag(t *testing.T) {
	path := writeConfig(t, "language: TS\nvalidate: false\n")
	cfg, err := LoadProjectConfig(path, t.TempDir())
	require.NoError(t, err)
	assert.Equal(t, domain.TypeScript, cfg.Language)
	assert.True(t, cfg.SkipValidation)
}

func TestLoadProjectConfigDetectsLanguage(t *testing.T) {
	proj := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(proj, "requirements.txt"), []byte("flask\n"), 0o644))

	// Файла конфигурации нет — язык определяется по файлам проекта.
	cfg, err := LoadProjectConfig(filepath.Join(proj, "нет.yaml"), proj)
	require.NoError(t, err)
	assert.Equal(t, domain.Python, cfg.Language)

	// Язык в конфиге главнее автоопределения.
	path := writeConfig(t, "language: rust\n")
	cfg, err = LoadProjectConfig(path, proj)
	require.NoError(t, err)
	assert.Equal(t, domain.Rust, cfg.Language)

	// Ничего не определилось — Go.
	cfg, err = LoadProjectConfig(filepath.Join(proj, "нет.yaml"), t.TempDir())
	require.NoError(t, err)
	assert.Equal(t, domain.Go, cfg.Language)
}

func TestLoadProjectConfigInvalid(t *testing.T) {
	proj := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(proj, "package.json"), []byte("{}"), 0o644))

	// Неизвестный язык: ошибка, но конфигурация рабочая (автоопределение).
	cfg, err := LoadProjectConfig(writeConfig(t, "language: cobol\n"), proj)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cobol")
	assert.Equal(t, domain.JavaScript, cfg.Language)

	// Битый YAML.
	cfg, err = LoadProjectConfig(writeConfig(t, "language: [\n"), proj)
	require.Error(t, err)
	assert.Equal(t, domain.JavaScript, cfg.Language)
}
