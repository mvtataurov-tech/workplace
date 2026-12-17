package app

import (
	"context"
	"errors"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

type fakeLister map[domain.Stage][]*domain.Artifact

func (f fakeLister) ListByStage(s domain.Stage) ([]*domain.Artifact, error) { return f[s], nil }

type fakeSyncer struct {
	calls  int
	order  []string
	prints map[string]string
	err    error
}

func (f *fakeSyncer) SyncDependencies(order []string, p map[string]string) (int, []string, error) {
	f.calls++
	f.order, f.prints = order, p
	return 2, []string{"requirements"}, f.err
}

func TestArtifactCacheSync(t *testing.T) {
	store := fakeLister{domain.StageRequirements: {{ID: "req_1", Title: "A", Content: "x"}}}
	cache := &fakeSyncer{}
	sync := NewArtifactCacheSync(store, cache)

	removed, changed, err := sync.Sync()
	require.NoError(t, err)
	assert.Equal(t, 2, removed)
	assert.Equal(t, []string{"requirements"}, changed)

	require.Len(t, cache.order, len(domain.AllStages))
	assert.Equal(t, string(domain.AllStages[0]), cache.order[0])
	before := cache.prints["requirements"]

	store[domain.StageRequirements][0].Content = "y"
	_, _, err = sync.Sync()
	require.NoError(t, err)
	assert.NotEqual(t, before, cache.prints["requirements"], "отпечаток зависит от содержимого")
	assert.Equal(t, cache.prints["epic"], fingerprint(nil))
}

func TestFingerprintOrderIndependent(t *testing.T) {
	a := &domain.Artifact{ID: "a", Content: "1"}
	b := &domain.Artifact{ID: "b", Content: "2"}
	assert.Equal(t, fingerprint([]*domain.Artifact{a, b}), fingerprint([]*domain.Artifact{b, a}))
}

func TestArtifactCacheSyncNilSafeAndError(t *testing.T) {
	var s *ArtifactCacheSync
	_, _, err := s.Sync()
	assert.NoError(t, err)
	_, _, err = NewArtifactCacheSync(fakeLister{}, nil).Sync()
	assert.NoError(t, err)

	_, _, err = NewArtifactCacheSync(fakeLister{}, &fakeSyncer{err: errors.New("диск")}).Sync()
	assert.Error(t, err)
}

// optsLLM запоминает параметры запроса.
type optsLLM struct {
	mockCodeLLM
	opts llm.ChatOptions
}

func (o *optsLLM) Chat(ctx context.Context, m []llm.Message, opts llm.ChatOptions) (*llm.Response, error) {
	o.opts = opts
	return o.mockCodeLLM.Chat(ctx, m, opts)
}

func TestCodeGeneratorSyncsCacheAndTagsRequest(t *testing.T) {
	store := newStoryStore()
	client := &optsLLM{mockCodeLLM: mockCodeLLM{response: pythonResponse}}

	gen := NewCodeGenerator(client, store, &mockGit{}, ProjectConfig{Language: domain.Python})
	gen.SetOutputDir(t.TempDir())
	gen.SetValidator(&fakeValidator{})
	syncer := &fakeSyncer{}
	gen.SetCacheSync(NewArtifactCacheSync(store, syncer))

	require.NoError(t, gen.GenerateCode("story_001"))
	assert.Equal(t, 1, syncer.calls, "кэш синхронизирован перед генерацией")
	assert.Equal(t, []string{"stories"}, client.opts.CacheTags)
}

func TestFingerprintIgnoresStatus(t *testing.T) {
	draft := &domain.Artifact{ID: "a", Content: "1", Status: domain.Draft}
	approved := &domain.Artifact{ID: "a", Content: "1", Status: domain.Approved}
	assert.Equal(t, fingerprint([]*domain.Artifact{draft}), fingerprint([]*domain.Artifact{approved}),
		"утверждение не меняет содержимое и не должно сбрасывать кэш")
	changed := &domain.Artifact{ID: "a", Content: "2"}
	assert.NotEqual(t, fingerprint([]*domain.Artifact{draft}), fingerprint([]*domain.Artifact{changed}))
}
