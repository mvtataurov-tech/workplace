// Package ui содержит компоненты пользовательского интерфейса
// TUI-приложения workplace: корневой компонент, сайдбар этапов
// и чат-панель с интеграцией LLM и Stage Manager.
package ui

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	workapp "github.com/mvtataurov-tech/workplace/internal/app"
	"github.com/mvtataurov-tech/workplace/internal/domain"
	gitmanager "github.com/mvtataurov-tech/workplace/internal/infrastructure/git"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/storage"
)

// Focus определяет, какая панель в данный момент активна.
type Focus int

const (
	FocusSidebar Focus = iota // фокус на левом сайдбаре
	FocusChat                 // фокус на правой чат-панели
)

// approvalCommand — команда утверждения текущего этапа,
// отправляемая из чата.
const approvalCommand = "утверждаю"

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

	sidebar      SidebarModel        // левый сайдбар со списком этапов
	chat         ChatModel           // правая чат-панель (внутри — LLM-клиент)
	stageManager *workapp.StageManager // менеджер этапов и их утверждения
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
	a := &App{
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
	a.sidebar = NewSidebar(a.stages)
	a.chat = NewChatPanel(client)

	// Stage Manager: артефакты в .workplace/, git-репозиторий —
	// текущая директория запуска (корень проекта).
	a.stageManager = workapp.NewStageManager(
		storage.NewFileStore(storage.DefaultDir),
		gitmanager.NewGitManager("."),
	)

	return a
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

// approveCurrentStage утверждает текущий этап через Stage Manager:
// обновляет статусы артефактов в хранилище, делает git-коммит
// «Approve <stage>» и продвигает этап. Результат показывается в чате.
func (a *App) approveCurrentStage() {
	// Название этапа из UI («Epic») → доменный Stage («epic»).
	stage, err := domain.ParseStage(a.CurrentStage())
	if err != nil {
		a.chat.AddSystemMessage("⚠ Ошибка утверждения: " + err.Error())
		return
	}

	if err := a.stageManager.Transition(stage, domain.Approved); err != nil {
		a.chat.AddSystemMessage("⚠ Ошибка утверждения этапа: " + err.Error())
		return
	}

	message := fmt.Sprintf("✓ Этап «%s» утверждён", stage)
	if a.currentStageIndex < len(a.stages)-1 {
		message += fmt.Sprintf(" → %s", a.stages[a.currentStageIndex+1])
	}
	a.chat.AddSystemMessage(message)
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

		// Команда «утверждаю» в чате: утверждение текущего этапа
		// (перехватываем Enter до передачи в чат-панель).
		if a.focus == FocusChat && msg.String() == "enter" &&
			strings.EqualFold(strings.TrimSpace(a.chat.InputText()), approvalCommand) {
			a.approveCurrentStage()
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
	// Статусы этапов берутся из Stage Manager и показываются иконками.
	sidebarView := a.sidebar.View(
		a.currentStageIndex,
		a.focus == FocusSidebar,
		a.stageManager.Statuses(),
	)

	chatWidth := a.width - 26 // 24 (ширина сайдбара) + разделитель
	if chatWidth < 10 {
		chatWidth = 10
	}

	chatView := a.chat.View(a.CurrentStage(), chatWidth, a.height, a.focus == FocusChat)

	// Соединяем панели горизонтально.
	body := lipgloss.JoinHorizontal(lipgloss.Top, sidebarView, chatView)

	return appStyle.Width(a.width).Height(a.height).Render(body)
}