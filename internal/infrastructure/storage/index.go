package storage

import (
	"os"
	"sync"
	"time"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// artifactMeta — метаданные артефакта из front-matter плюс отпечаток файла
// (mtime и размер) для проверки актуальности записи индекса.
type artifactMeta struct {
	stage   domain.Stage // этап по типу артефакта ("" — неизвестный тип)
	status  domain.Status
	modTime time.Time
	size    int64
}

// ArtifactIndex — in-memory индекс метаданных артефактов FileStore.
//
// Зачем: ListByStage при каждом вызове открывал и читал голову каждого .md
// файла. Индекс запоминает этап (и статус) артефакта вместе с отпечатком
// файла; пока файл не менялся (mtime+size совпадают), этап известен без
// единого чтения с диска. Изменился файл — запись считается устаревшей и
// перестраивается при следующем проходе.
//
// Индекс никогда не даёт ложных решений «взять/пропустить»: пропуск по
// индексу эквивалентен пропуску по headStage (тот же строгий разбор
// front-matter), а полный Load выполняется для всех совпавших файлов.
type ArtifactIndex struct {
	mu      sync.RWMutex
	entries map[string]artifactMeta // ключ — ID артефакта (имя файла без .md)
}

func newArtifactIndex() *ArtifactIndex {
	return &ArtifactIndex{entries: map[string]artifactMeta{}}
}

// get возвращает метаданные, если запись есть и файл с момента индексации
// не менялся. info может быть nil (нет статистики файла) — тогда промах.
func (ix *ArtifactIndex) get(id string, info os.FileInfo) (artifactMeta, bool) {
	if ix == nil || info == nil {
		return artifactMeta{}, false
	}
	ix.mu.RLock()
	m, ok := ix.entries[id]
	ix.mu.RUnlock()
	if !ok {
		return artifactMeta{}, false
	}
	if m.modTime.Equal(info.ModTime()) && m.size == info.Size() {
		return m, true
	}
	return artifactMeta{}, false // файл изменился — индекс устарел
}

// put сохраняет (или обновляет) метаданные артефакта.
func (ix *ArtifactIndex) put(id string, m artifactMeta) {
	if ix == nil {
		return
	}
	ix.mu.Lock()
	ix.entries[id] = m
	ix.mu.Unlock()
}

// invalidate удаляет запись индекса артефакта.
func (ix *ArtifactIndex) invalidate(id string) {
	if ix == nil {
		return
	}
	ix.mu.Lock()
	delete(ix.entries, id)
	ix.mu.Unlock()
}
