// Package domain содержит доменные модели приложения workplace:
// артефакты проекта (эпики, требования и т.д.) и этапы
// жизненного цикла разработки.
package domain

import (
	"fmt"
	"strings"
)

// ArtifactType — тип артефакта проекта.
type ArtifactType string

const (
	Epic            ArtifactType = "epic"         // эпик — крупная функциональность
	Requirement     ArtifactType = "requirement"  // требование к системе
	Architecture    ArtifactType = "architecture" // архитектурное решение
	ArtifactFeature ArtifactType = "feature"      // функция продукта
	ArtifactStory   ArtifactType = "story"        // пользовательская история
)

// AllTypes — все возможные типы артефактов.
var AllTypes = []ArtifactType{Epic, Requirement, Architecture, ArtifactFeature, ArtifactStory}

// ParseArtifactType разбирает строку в тип артефакта (регистронезависимо).
// Используется инструментами агента и парсингом входных данных.
func ParseArtifactType(s string) (ArtifactType, error) {
	normalized := ArtifactType(strings.ToLower(strings.TrimSpace(s)))
	for _, t := range AllTypes {
		if t == normalized {
			return t, nil
		}
	}
	return "", fmt.Errorf("domain: неизвестный тип артефакта %q (epic, requirement, "+
		"architecture, feature, story)", s)
}

// Status — статус прохождения артефакта.
type Status string

const (
	Draft    Status = "draft"    // черновик
	Review   Status = "review"   // на ревью
	Approved Status = "approved" // утверждён
)

// AllStatuses — все возможные статусы.
var AllStatuses = []Status{Draft, Review, Approved}

// Artifact — единица знания проекта: артефакт одного из этапов,
// хранящийся как Markdown-файл с YAML front-matter.
type Artifact struct {
	ID     string       // уникальный идентификатор (например, epic_001)
	Type   ArtifactType // тип артефакта
	Title  string       // заголовок
	Status Status       // текущий статус

	// Metadata — произвольные дополнительные поля
	// (author, version, links и т.п.).
	Metadata map[string]string

	// Content — тело артефакта в Markdown (всё после front-matter).
	Content string
}

// Validate проверяет обязательные поля и допустимость значений.
func (a *Artifact) Validate() error {
	if a == nil {
		return fmt.Errorf("domain: artifact: nil")
	}
	if a.ID == "" {
		return fmt.Errorf("domain: артефакт: пустой ID")
	}
	if a.Title == "" {
		return fmt.Errorf("domain: артефакт %q: пустой заголовок", a.ID)
	}
	if !IsValidType(a.Type) {
		return fmt.Errorf("domain: артефакт %q: неизвестный тип %q", a.ID, a.Type)
	}
	if !IsValidStatus(a.Status) {
		return fmt.Errorf("domain: артефакт %q: неизвестный статус %q", a.ID, a.Status)
	}
	return nil
}

// IsValidType проверяет, известен ли тип артефакта.
func IsValidType(t ArtifactType) bool {
	for _, valid := range AllTypes {
		if t == valid {
			return true
		}
	}
	return false
}

// IsValidStatus проверяет, известен ли статус.
func IsValidStatus(s Status) bool {
	for _, valid := range AllStatuses {
		if s == valid {
			return true
		}
	}
	return false
}
