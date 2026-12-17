package domain

import (
	"fmt"
	"strings"
)

// Stage — этап жизненного цикла разработки (как пункты сайдбара TUI).
type Stage string

const (
	StageEpic           Stage = "epic"           // эпик
	StageRequirements   Stage = "requirements"   // требования
	StageArchitecture   Stage = "architecture"   // архитектура
	StageFeatures       Stage = "features"       // функции
	StageStories        Stage = "stories"        // пользовательские истории
	StageImplementation Stage = "implementation" // реализация
	StageBuild          Stage = "build"          // сборка
)

// AllStages — все этапы в порядке следования.
var AllStages = []Stage{
	StageEpic,
	StageRequirements,
	StageArchitecture,
	StageFeatures,
	StageStories,
	StageImplementation,
	StageBuild,
}

// ParseStage разбирает строку в этап (регистронезависимо).
func ParseStage(s string) (Stage, error) {
	normalized := Stage(strings.ToLower(strings.TrimSpace(s)))
	for _, stage := range AllStages {
		if stage == normalized {
			return stage, nil
		}
	}
	return "", fmt.Errorf("domain: неизвестный этап %q", s)
}

// StageForType сопоставляет тип артефакта с этапом,
// на котором он создаётся.
func StageForType(t ArtifactType) (Stage, error) {
	switch t {
	case Epic:
		return StageEpic, nil
	case Requirement:
		return StageRequirements, nil
	case Architecture:
		return StageArchitecture, nil
	case ArtifactFeature:
		return StageFeatures, nil
	case ArtifactStory:
		return StageStories, nil
	default:
		return "", fmt.Errorf("domain: неизвестный тип артефакта %q", t)
	}
}
