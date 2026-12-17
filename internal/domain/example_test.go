// Примеры использования доменных моделей.
package domain

import (
	"fmt"
)

// ExampleStageForType — сопоставление типа артефакта с этапом.
func ExampleStageForType() {
	stage, err := StageForType(Requirement)
	if err != nil {
		panic(err)
	}
	fmt.Println(stage) // requirements
}

// ExampleParseStage — разбор строки в этап (регистронезависимо).
func ExampleParseStage() {
	stage, err := ParseStage("Architecture")
	if err != nil {
		panic(err)
	}
	fmt.Println(stage) // architecture
}
