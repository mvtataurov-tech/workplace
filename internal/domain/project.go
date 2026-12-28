package domain

import (
	"errors"
	"strings"
	"time"
)

// Project — сущность проекта рабочего места: именованный набор задач,
// привязанный к репозиторию на диске. Активный проект определяет, куда
// сохраняются новые задачи и артефакты.
type Project struct {
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	RepositoryPath string    `json:"repository_path"`
	Description    string    `json:"description,omitempty"`
	IsActive       bool      `json:"is_active"`
	CreatedAt      time.Time `json:"created_at"`
}

// Validate проверяет обязательные поля проекта: ID и имя не должны быть
// пустыми. RepositoryPath и Description могут отсутствовать.
func (p *Project) Validate() error {
	if p == nil {
		return errors.New("domain: проект — nil")
	}
	if strings.TrimSpace(p.ID) == "" {
		return errors.New("domain: проект: пустой ID")
	}
	if strings.TrimSpace(p.Name) == "" {
		return errors.New("domain: проект " + p.ID + ": пустое имя")
	}
	return nil
}
