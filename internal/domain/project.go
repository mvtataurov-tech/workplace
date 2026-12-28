package domain

import (
	"fmt"
	"strings"
	"time"
)

// ProjectMode — режим работы проекта.
type ProjectMode string

const (
	// ModeProduction — «Производственный процесс»: обязательные Feature/Story,
	// этапы (Requirements, Architecture, Code), контекст из артефактов,
	// строгий ReAct-цикл с подтверждением рискованных операций.
	ModeProduction ProjectMode = "production"
	// ModeStalker — «Сталкер»: лёгкий режим прямого чата без обязательной
	// иерархии задач и этапов; агент — парный программист с упрощённым
	// подтверждением (авто — чтение/поиск, запрос — запись и shell).
	ModeStalker ProjectMode = "stalker"
)

// IsValidProjectMode проверяет, известен ли режим проекта.
func IsValidProjectMode(m ProjectMode) bool {
	return m == ModeProduction || m == ModeStalker
}

// ParseProjectMode разбирает режим из строки (регистронезависимо).
// Пустая строка — ModeProduction (обратная совместимость со старыми
// проектами без поля mode).
func ParseProjectMode(s string) (ProjectMode, error) {
	norm := ProjectMode(strings.ToLower(strings.TrimSpace(s)))
	if norm == "" {
		return ModeProduction, nil
	}
	if IsValidProjectMode(norm) {
		return norm, nil
	}
	return "", fmt.Errorf("domain: неизвестный режим проекта %q (production, stalker)", s)
}

// Project — проект workplace: именованный git-репозиторий, с которым
// работает приложение. Активный проект (ровно один) задаёт рабочие
// директории ContextBuilder и CodeGenerator.
type Project struct {
	ID             string      `json:"id"`              // уникальный идентификатор (proj_workplace)
	Name           string      `json:"name"`            // название
	RepositoryPath string      `json:"repository_path"` // путь к репозиторию
	Description    string      `json:"description"`     // описание (опционально)
	IsActive       bool        `json:"is_active"`       // активный проект приложения
	Mode           ProjectMode `json:"mode"`            // режим работы (пусто → ModeProduction)
	CreatedAt      time.Time   `json:"created_at"`      // время создания (проставляет хранилище)
}

// Validate проверяет обязательные поля Project.
func (p *Project) Validate() error {
	if p == nil {
		return fmt.Errorf("domain: project: nil")
	}
	if p.ID == "" {
		return fmt.Errorf("domain: project: пустой ID")
	}
	if strings.TrimSpace(p.Name) == "" {
		return fmt.Errorf("domain: project %q: пустое название", p.ID)
	}
	if strings.TrimSpace(p.RepositoryPath) == "" {
		return fmt.Errorf("domain: project %q: не указан путь к репозиторию", p.ID)
	}
	if p.Mode != "" && !IsValidProjectMode(p.Mode) {
		return fmt.Errorf("domain: project %q: неизвестный режим %q", p.ID, p.Mode)
	}
	return nil
}

// ProjectRequest — DTO тела запроса на создание/обновление проекта
// (POST /api/projects, PUT /api/projects/{id}). ID при создании
// генерирует хранилище; IsActive управляется только через select.
// Mode: пусто — при создании ModeProduction, при обновлении режим
// сохраняется.
type ProjectRequest struct {
	Name           string `json:"name"`
	RepositoryPath string `json:"repository_path"`
	Description    string `json:"description"`
	Mode           string `json:"mode,omitempty"`
}

// Validate проверяет обязательные поля запроса.
func (r *ProjectRequest) Validate() error {
	if r == nil {
		return fmt.Errorf("domain: project request: nil")
	}
	if strings.TrimSpace(r.Name) == "" {
		return fmt.Errorf("domain: project request: пустое название")
	}
	if strings.TrimSpace(r.RepositoryPath) == "" {
		return fmt.Errorf("domain: project request: не указан путь к репозиторию")
	}
	return nil
}
