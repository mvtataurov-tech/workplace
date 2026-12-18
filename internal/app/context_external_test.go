package app

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/storage"
	"github.com/mvtataurov-tech/workplace/internal/testutil"
)

// fakeFetcher — внешний источник для тестов.
type fakeFetcher struct {
	docs  map[string]string // external_id → Markdown
	err   error
	delay time.Duration
	calls int32
}

func (f *fakeFetcher) FetchExternal(ctx context.Context, ref domain.ExternalRef) (*domain.ExternalDocument, error) {
	atomic.AddInt32(&f.calls, 1)
	if f.delay > 0 {
		select {
		case <-time.After(f.delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if f.err != nil {
		return nil, f.err
	}
	return &domain.ExternalDocument{ID: ref.ID, Content: f.docs[ref.ID]}, nil
}

func externalStore(t *testing.T) *storage.FileStore {
	t.Helper()
	s := storage.NewFileStore(t.TempDir())
	for _, a := range []*domain.Artifact{
		testutil.NewArtifact(testutil.WithID("req_001"), testutil.WithType(domain.Requirement), testutil.WithTitle("Вход"),
			testutil.WithContent("локальное требование"),
			testutil.WithMetadata(map[string]string{"external_id": "12345", "external_url": "https://c.atlassian.net/wiki/spaces/ENG/pages/12345"})),
		testutil.NewArtifact(testutil.WithID("req_002"), testutil.WithType(domain.Requirement), testutil.WithTitle("Без ссылки"),
			testutil.WithContent("только локальное")),
		testutil.NewArtifact(testutil.WithID("story_001"), testutil.WithType(domain.ArtifactStory), testutil.WithTitle("История"),
			testutil.WithContent("локальная история"), testutil.WithMetadata(map[string]string{"external_id": "WP-7"})),
	} {
		require.NoError(t, s.Save(a))
	}
	return s
}

func TestContextBuildForStageUsesExternalContent(t *testing.T) {
	store := externalStore(t)
	f := &fakeFetcher{docs: map[string]string{"12345": "актуальный текст из Confluence"}}
	b := NewContextBuilder(store)
	b.SetExternal(f, 0)

	msgs, err := b.BuildForStage(domain.StageRequirements)
	require.NoError(t, err)
	var text string
	for _, m := range msgs {
		text += m.Content + "\n"
	}
	assert.Contains(t, text, "[Внешний источник: Confluence] Актуальные требования:\nактуальный текст из Confluence")
	assert.NotContains(t, text, "локальное требование", "внешняя версия заменяет локальную")
	assert.Contains(t, text, "только локальное", "артефакт без ссылки не затронут")
	assert.EqualValues(t, 1, f.calls)
	assert.Empty(t, b.ExternalWarnings())
}

func TestContextBuildForStoryUsesExternalStoryAndRequirements(t *testing.T) {
	store := externalStore(t)
	f := &fakeFetcher{docs: map[string]string{"12345": "требование v2", "WP-7": "история из Jira"}}
	b := NewContextBuilder(store)
	b.SetExternal(f, time.Second)

	msgs, err := b.BuildForStory("story_001")
	require.NoError(t, err)
	var text string
	for _, m := range msgs {
		text += m.Content + "\n"
	}
	assert.Contains(t, text, "[Внешний источник: Jira] Актуальные требования:\nистория из Jira")
	assert.Contains(t, text, "[Внешний источник: Confluence] Актуальные требования:\nтребование v2")
	assert.NotContains(t, text, "локальная история")
}

func TestContextFallsBackToLocalWhenExternalFails(t *testing.T) {
	cases := map[string]*fakeFetcher{
		"ошибка":       {err: errors.New("mcp: HTTP 503")},
		"таймаут":      {delay: 2 * time.Second},
		"пустой ответ": {docs: map[string]string{}},
	}
	for name, f := range cases {
		t.Run(name, func(t *testing.T) {
			store := externalStore(t)
			b := NewContextBuilder(store)
			b.SetExternal(f, 50*time.Millisecond)
			var logged []string
			b.SetExternalLogger(func(s string) { logged = append(logged, s) })

			start := time.Now()
			msgs, err := b.BuildForStory("story_001")
			require.NoError(t, err, "сборка не прерывается")
			assert.Less(t, time.Since(start), time.Second)

			var text string
			for _, m := range msgs {
				text += m.Content + "\n"
			}
			assert.Contains(t, text, "локальная история")
			assert.Contains(t, text, "локальное требование")
			assert.NotContains(t, text, "Внешний источник")
			require.NotEmpty(t, b.ExternalWarnings())
			assert.Contains(t, b.ExternalWarnings()[0], "использована локальная копия")
			assert.Equal(t, len(b.ExternalWarnings()), len(logged))
		})
	}
}

func TestContextWithoutExternalIsUnchanged(t *testing.T) {
	store := externalStore(t)
	b := NewContextBuilder(store)
	msgs, err := b.BuildForStage(domain.StageRequirements)
	require.NoError(t, err)
	var text strings.Builder
	for _, m := range msgs {
		text.WriteString(m.Content)
	}
	assert.Contains(t, text.String(), "локальное требование")
	assert.Nil(t, b.ExternalWarnings())

	b.SetExternal(&fakeFetcher{}, 0)
	b.SetExternal(nil, 0)
	assert.Nil(t, b.ExternalWarnings(), "SetExternal(nil) отключает источник")
}

func TestCodeGeneratorPassesExternalToBuilder(t *testing.T) {
	store := externalStore(t)
	g := NewCodeGenerator(nil, store, nil)
	f := &fakeFetcher{err: errors.New("down")}
	g.SetExternal(f, 0)
	_, err := g.builder.BuildForStory("story_001")
	require.NoError(t, err)
	assert.NotEmpty(t, g.ExternalWarnings())
}
