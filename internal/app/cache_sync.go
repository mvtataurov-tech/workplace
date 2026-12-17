package app

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// cacheSyncer — необходимый ArtifactCacheSync метод кэша LLM.
// llm.Cache его удовлетворяет структурно.
type cacheSyncer interface {
	SyncDependencies(order []string, fingerprints map[string]string) (int, []string, error)
}

// stageLister — чтение артефактов этапа.
type stageLister interface {
	ListByStage(stage domain.Stage) ([]*domain.Artifact, error)
}

// ArtifactCacheSync связывает кэш ответов LLM с артефактами проекта:
// вычисляет отпечаток артефактов каждого этапа и передаёт его кэшу.
// Если артефакты этапа изменились (например, Requirements), кэш этого
// этапа и всех последующих (Story и т.д.) становится недействительным.
type ArtifactCacheSync struct {
	store stageLister
	cache cacheSyncer
}

// NewArtifactCacheSync создаёт синхронизатор. При nil-кэше Sync ничего не делает.
func NewArtifactCacheSync(store stageLister, cache cacheSyncer) *ArtifactCacheSync {
	return &ArtifactCacheSync{store: store, cache: cache}
}

// StageTag возвращает тег кэша для этапа.
func StageTag(stage domain.Stage) string { return string(stage) }

// Sync сверяет текущее состояние артефактов с запомненным и удаляет устаревшие
// записи кэша. Возвращает число удалённых записей и изменившиеся этапы.
func (s *ArtifactCacheSync) Sync() (int, []string, error) {
	if s == nil || s.cache == nil || s.store == nil {
		return 0, nil, nil
	}
	order := make([]string, 0, len(domain.AllStages))
	prints := make(map[string]string, len(domain.AllStages))
	for _, stage := range domain.AllStages {
		list, err := s.store.ListByStage(stage)
		if err != nil {
			return 0, nil, fmt.Errorf("app: артефакты этапа %s: %w", stage, err)
		}
		tag := StageTag(stage)
		order = append(order, tag)
		prints[tag] = fingerprint(list)
	}
	return s.cache.SyncDependencies(order, prints)
}

// fingerprint — устойчивый к порядку хэш содержимого артефактов.
func fingerprint(list []*domain.Artifact) string {
	parts := make([]string, 0, len(list))
	for _, a := range list {
		if a == nil {
			continue
		}
		keys := make([]string, 0, len(a.Metadata))
		for k := range a.Metadata {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		meta := ""
		for _, k := range keys {
			meta += k + "=" + a.Metadata[k] + ";"
		}
		parts = append(parts, fmt.Sprintf("%s|%s|%s|%s|%s", a.ID, a.Type, a.Title, a.Status, meta+"\x00"+a.Content))
	}
	sort.Strings(parts)
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}
