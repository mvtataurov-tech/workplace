//go:build integration

package integration

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/app"
	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/testutil"
)

func TestContextBuilderReadsRealArtifactsAndSources(t *testing.T) {
	p := newProject(t)
	saveArtifacts(t, p)
	require.NoError(t, os.WriteFile(filepath.Join(p.Dir, "util.go"), []byte("package x\n\nfunc Helper() {}\n"), 0o644))

	b := app.NewContextBuilder(p.Store)
	b.SetSourceDir(p.Dir)
	b.SetSourceExtensions([]string{".go"})

	msgs, err := b.BuildForStory("story_001")
	require.NoError(t, err)
	var all string
	for _, m := range msgs {
		all += m.Content + "\n"
	}
	assert.Contains(t, all, "Один пакет hello")
	assert.Contains(t, all, "Hello")
	assert.Contains(t, all, "func Helper")
	assert.NotContains(t, all, "README", "файлы не из списка расширений не читаются")
}

func TestContextBuilderRespectsTokenBudgetWithLargeArtifacts(t *testing.T) {
	p := newProject(t)
	saveArtifacts(t, p)
	require.NoError(t, p.Store.Save(testutil.NewArtifact(testutil.WithID("req_big"),
		testutil.WithType(domain.Requirement), testutil.WithTitle("Огромное"),
		testutil.WithContent(testutil.LargeContent(200)))))

	b := app.NewContextBuilder(p.Store)
	b.SetMaxTokens(1500)
	msgs, err := b.BuildForStory("story_001")
	require.NoError(t, err)
	total := 0
	for _, m := range msgs {
		total += len(m.Content)
	}
	assert.Less(t, total, 200*1024, "большой артефакт обрезан, контекст не раздут")
	assert.NotEmpty(t, msgs)
}

func TestContextBuilderRejectsNonStory(t *testing.T) {
	p := newProject(t)
	saveArtifacts(t, p)
	_, err := app.NewContextBuilder(p.Store).BuildForStory("epic_001")
	require.Error(t, err)
	_, err = app.NewContextBuilder(p.Store).BuildForStory("nope")
	require.Error(t, err)
}
