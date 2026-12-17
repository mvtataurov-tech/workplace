// Package ui содержит компоненты пользовательского интерфейса
// TUI-приложения workplace: корневой компонент, сайдбар этапов
// и чат-панель с интеграцией LLM.
package ui

import (
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// Focus определяет, какая панель в данный момент активна.
type Focus int

const (
	FocusSidebar Focus = iota // фокус на левом сайдбаре
	FocusChat                 // фокус на правой чат-панели
)

// --- Стили тёмной темы -------------------------------------------------

var (
	bgColor     = lipgloss.Color("#2b2b2b") // тёмно-серый фон
	fgColor     = lipgloss.Color("#ffffff") // белый текст
	accentColor = lipgloss.Color("#7aa2f7") // акцентный (голубой) для выделения
)

var (
	// appStyle — общий стиль всего приложения.
	appStyle = lipgloss.NewStyle().
		Background(bgColor).
		Foreground(fgColor)

	// titleStyle — заголовки панелей.
	titleStyle = lipgloss.NewStyle().
		Bold(true).
		Foreground(accentColor)

	// focusStyle — подпись индикатора фокуса внизу сайдбара.
	focusStyle = lipgloss.NewStyle().
		Faint(true)
)

// App — корневой компонент приложения (модель bubbletea).
type App struct {
	stages            []string // список этапов жизненного цикла
	currentStageIndex int      // индекс выбранного этапа
	focus             Focus    // активная панель
	width, height     int      // размеры терминала

	sidebar SidebarModel // левый сайдбар со списком этапов
	chat    ChatModel    // правая чат-панель (внутри — LLM-клиент)
}

// NewApp создаёт приложение с LLM-клиентом из конфигурации по умолчанию:
// JSON-файл не указан, настройки берутся из переменных окружения
// WORKPLACE_LLM_ENDPOINT / WORKPLACE_LLM_API_KEY / WORKPLACE_LLM_MODEL.
func NewApp() *App {
	cfg, _ := llm.LoadConfig("")
	return NewAppWithClient(llm.NewLLMClient(cfg))
}

// NewAppWithClient создаёт приложение с указанным LLM-клиентом.
func NewAppWithClient(client llm.LLMProvider) *App {
	app := &App{
		stages: []string{
			"Epic",
			"Requirements",
			"Architecture",
			"Features",
			"Stories",
			"Implementation",
			"Build",
		},
		focus: FocusSidebar, // по фокус на сайдбаре
	}
	app.sidebar = NewSidebar(app.stages)
	app.chat = NewChatPanel(client)
	return app
}

// Init — обязательный метод интерфейса tea.Model.
func (a *App) Init() tea.Cmd {
	return nil // команд на старте нет
}

// NextStage переключает выделение на следующий этап.
func (a *App) NextStage() {
	if a.currentStageIndex < len(a.stages)-1 {
		a.currentStageIndex++
	}
}

// PrevStage переключает выделение на предыдущий этап.
func (a *App) PrevStage() {
	if a.currentStageIndex > 0 {
		a.currentStageIndex--
	}
}

// CurrentStage возвращает название текущего этапа.
func (a *App) CurrentStage() string {
	return a.stages[a.currentStageIndex]
}

// Update — обработка сообщений bubbletea (клавиши, размеры окна,
// фрагменты потокового ответа LLM).
func (a *App) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		// Запомнили размеры терминала для корректной отрисовки.
		a.width, a.height = msg.Width, msg.Height
		return a, nil

	case llmChunkMsg:
		// Фрагмент ответа LLM обрабатываем независимо от фокуса,
		// чтобы стриминг продолжался, даже если пользователь
		// переключился на сайдбар.
		var cmd tea.Cmd
		a.chat, cmd = a.chat.Update(msg)
		return a, cmd

	case tea.KeyMsg:
		switch msg.String() {
		case "ctrl+c", "q":
			// Выход из приложения.
			return a, tea.Quit

		case "esc":
			// Esc — выход из приложения.
			return a, tea.Quit

		case "tab":
			// Tab — переключение фокуса между сайдбаром и чатом.
			if a.focus == FocusSidebar {
				a.focus = FocusChat
			} else {
				a.focus = FocusSidebar
			}
			return a, nil

		case "up", "k":
			// Стрелка вверх — предыдущий этап.
			a.PrevStage()
			return a, nil

		case "down", "j":
			// Стрелка вниз — следующий этап.
			a.NextStage()
			return a, nil
		}
	}

	// Остальные клавиши передаём чат-панели, если она в фокусе
	// (ввод текста сообщений).
	if a.focus == FocusChat {
		var cmd tea.Cmd
		a.chat, cmd = a.chat.Update(msg)
		return a, cmd
	}

	return a, nil
}

// View — отрисовка интерфейса: сайдбар слева, чат справа.
func (a *App) View() string {
	// Сайдбар занимает фиксированную ширину, остальное место — чату.
	sidebarView := a.sidebar.View(a.currentStageIndex, a.focus == FocusSidebar)

	chatWidth := a.width - 26 // 24 (ширина сайдбара) + разделитель
	if chatWidth < 10 {
		chatWidth = 10
	}

	chatView := a.chat.View(a.CurrentStage(), chatWidth, a.height, a.focus == FocusChat)

	// Соединяем панели горизонтально.
	body := lipgloss.JoinHorizontal(lipgloss.Top, sidebarView, chatView)

	return appStyle.Width(a.width).Height(a.height).Render(body)
}