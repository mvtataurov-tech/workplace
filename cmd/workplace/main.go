// Точка входа TUI-приложения workplace.
//
// Запуск:
//
//	go run ./cmd/workplace
package main

import (
	"fmt"
	"os"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/mvtataurov-tech/workplace/internal/ui"
)

func main() {
	// Создаём корневой компонент приложения.
	app := ui.NewApp()

	// tea.WithAltScreen — работаем в альтернативном буфере экрана,
	// чтобы интерфейс не смешивался с выводом терминала.
	p := tea.NewProgram(app, tea.WithAltScreen())

	if _, err := p.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "ошибка запуска TUI: %v\n", err)
		os.Exit(1)
	}
}
