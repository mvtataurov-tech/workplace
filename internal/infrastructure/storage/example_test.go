// Примеры использования Artifact Store.
// Примеры не выполняются автоматически (нет комментария Output).
package storage

import (
	"fmt"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// ExampleFileStore — сохранение, загрузка и смена статуса артефакта.
func ExampleFileStore() {
	// Хранилище в папке .workplace/ проекта.
	store := NewFileStore(".workplace")

	// Сохраняем эпик (файл .workplace/epic_001.md).
	err := store.Save(&domain.Artifact{
		ID:       "epic_001",
		Type:     domain.Epic,
		Title:    "Система авторизации",
		Content:  "# Эпик\n\nОписание эпика авторизации.",
		Status:   domain.Draft,
		Metadata: map[string]string{"author": "tataurov"},
	})
	if err != nil {
		panic(err)
	}

	// Загружаем обратно.
	artifact, err := store.Load("epic_001")
	if err != nil {
		panic(err)
	}
	fmt.Println(artifact.Title, artifact.Status) // Система авторизации draft

	// Отправляем на ревью.
	if err := store.UpdateStatus("epic_001", domain.Review); err != nil {
		panic(err)
	}

	// Список всех эпиков.
	epics, err := store.ListByStage(domain.StageEpic)
	if err != nil {
		panic(err)
	}
	for _, e := range epics {
		fmt.Println(e.ID, e.Status) // epic_001 review
	}
}
