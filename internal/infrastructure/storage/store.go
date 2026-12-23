// Package storage отвечает за хранение артефактов проекта:
// интерфейс хранилища и файловая реализация (Markdown + YAML front-matter
// в папке .workplace/).
package storage

import (
	"errors"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// ErrNotFound — артефакт не найден в хранилище.
var ErrNotFound = errors.New("storage: артефакт не найден")

// ArtifactStore — интерфейс хранилища артефактов.
// Реализации: FileStore (файлы), в будущем — БД или удалённое хранилище.
type ArtifactStore interface {
	// Save сохраняет (или перезаписывает) артефакт.
	Save(artifact *domain.Artifact) error

	// Load загружает артефакт по идентификатору.
	// Если не найден — возвращает ошибку, оборачивающую ErrNotFound.
	Load(id string) (*domain.Artifact, error)

	// UpdateStatus изменяет статус артефакта (draft/review/approved).
	UpdateStatus(id string, status domain.Status) error

	// ListByStage возвращает все артефакты указанного этапа,
	// отсортированные по ID.
	ListByStage(stage domain.Stage) ([]*domain.Artifact, error)
}

// BatchStatusUpdater — необязательный интерфейс: хранилище, умеющее
// обновлять статусы нескольких артефактов за один проход. Вызывающий код
// проверяет его через type assertion и при отсутствии идёт циклом
// по UpdateStatus (FileStore реализует).
type BatchStatusUpdater interface {
	UpdateStatuses(updates map[string]domain.Status) error
}
