package ui

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestAppInitialization проверяет, что приложение корректно инициализируется.
func TestAppInitialization(t *testing.T) {
    app := NewApp()
    assert.NotNil(t, app)
    assert.Equal(t, 7, len(app.stages)) // 7 этапов
}

// TestStageNavigation проверяет навигацию по этапам стрелками.
func TestStageNavigation(t *testing.T) {
    app := NewApp()
    app.NextStage()
    assert.Equal(t, 1, app.currentStageIndex)
}
