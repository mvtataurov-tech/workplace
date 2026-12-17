// Package ui содержит компоненты пользовательского интерфейса
// TUI-приложения workplace: корневой компонент, сайдбар этапов,
// чат-панель с интеграцией LLM и Stage Manager, code_view панель
// сборки (Shell Runner) и генерацию CI/CD workflow.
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
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/shell"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/storage"
)

// Focus определяет, какая панель в данный момент активна.
type Focus int

const (
	FocusSidebar Focus = iota // фокус на левом сайдбаре
	FocusChat                 // фокус на правой панели (чат или build)
	FocusTasks                // фокус на дереве задач в сайдбаре
)

// approvalCommand — команда утверждения текущего этапа,
// отправляемая из чата.
const approvalCommand = "утверждаю"

// ciDialogPrompt — сообщение-приглашение диалога генерации CI/CD.
const ciDialogPrompt = "CI/CD: введите шаги через «;» в формате [имя:] команда.\n" +
	"Пустой ввод — стандартный Go CI (build + test). Esc — отмена."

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

	sidebar      SidebarModel           // левый сайдбар со списком этапов
	chat         ChatModel              // правая чат-панель (внутри — LLM-клиент)
	build        BuildModel             // code_view панель сборки (Shell Runner)
	showBuild    bool                   // показывать панель сборки вместо чата
	ciDialog     bool                   // идёт диалог генерации CI/CD workflow
	stageManager *workapp.StageManager  // менеджер этапов и их утверждения
	ciGenerator  *workapp.CICDGenerator // генератор GitHub Actions workflow
	tasks        *TaskTracker           // дерево задач Epic → Feature → Story
	taskService  *workapp.TaskService   // бизнес-логика таск-трекера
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

	// Shell Runner для панели сборки: стандартный раннер с таймаутом.
	a.build = NewBuildModel(shell.NewShellRunner())

	// Stage Manager и CI-генератор: артефакты в .workplace/, git-репозиторий —
	// текущая директория запуска (корень проекта).
	gitMgr := gitmanager.NewGitManager(".")
	a.stageManager = workapp.NewStageManager(
		storage.NewFileStore(storage.DefaultDir),
		gitMgr,
	)
	a.ciGenerator = workapp.NewCICDGenerator(gitMgr)

	// Таск-трекер: features/ и stories/ в .workplace/, ветки — через git.
	// Корень дерева — первый эпик из хранилища артефактов.
	a.tasks = NewTaskTracker()
	taskSvc := workapp.NewTaskService(storage.NewTaskStore(storage.DefaultDir), gitMgr)
	if epics, err := storage.NewFileStore(storage.DefaultDir).ListByStage(domain.StageEpic); err == nil && len(epics) > 0 {
		taskSvc.SetEpic(epics[0].ID, epics[0].Title)
	}
	a.SetTaskService(taskSvc)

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

// startBuild запускает сборку в code_view панели: открывает панель
// вместо чата и стримит вывод команды. Пустая команда — из окружения
// (WORKPLACE_BUILD_CMD) или DefaultBuildCommand.
func (a *App) startBuild(command string) tea.Cmd {
	a.showBuild = true
	return a.build.Start(command, ".")
}

// runCIGenerate генерирует GitHub Actions workflow из ввода диалога:
// пустой ввод — стандартная Go-конфигурация, иначе шаги разбираются
// ParseCISteps. Результат (путь к файлу или ошибка) показывается в чате.
func (a *App) runCIGenerate(input string) tea.Cmd {
	cfg := workapp.DefaultCIConfig()

	if input = strings.TrimSpace(input); input != "" {
		steps := workapp.ParseCISteps(input)
		if len(steps) == 0 {
			a.chat.AddSystemMessage("⚠ CI: не удалось разобрать шаги")
			return nil
		}
		cfg.Steps = steps
	}

	path, err := a.ciGenerator.Generate(cfg, true)
	if err != nil {
		a.chat.AddSystemMessage("⚠ Ошибка генерации CI: " + err.Error())
		return nil
	}

	a.chat.ClearInput()
	a.chat.AddSystemMessage(fmt.Sprintf(
		"✓ CI сгенерирован: %s (%d шагов) + git-коммит", path, len(cfg.Steps),
	))
	return nil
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
// фрагменты потокового ответа LLM, строки вывода сборки).
func (a *App) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		// Запомнили размеры терминала для корректной отрисовки.
		a.width, a.height = msg.Width, msg.Height
		return a, nil

	case buildLineMsg, buildDoneMsg:
		// Сообщения панели сборки обрабатываем независимо от фокуса,
		// чтобы стриминг продолжался при переключении на сайдбар.
		if !a.showBuild {
			return a, nil
		}
		var cmd tea.Cmd
		a.build, cmd = a.build.Update(msg)
		return a, cmd

	case llmChunkMsg:
		// Фрагмент ответа LLM обрабатываем независимо от фокуса,
		// чтобы стриминг продолжался, даже если пользователь
		// переключился на сайдбар.
		var cmd tea.Cmd
		a.chat, cmd = a.chat.Update(msg)
		return a, cmd

	case taskSyncMsg:
		a.handleTaskSync(msg)
		return a, nil

	case tea.KeyMsg:
		// Фокус на дереве задач: навигация, Enter, синхронизация.
		if a.focus == FocusTasks {
			if handled, cmd := a.handleTaskKey(msg.String()); handled {
				return a, cmd
			}
		}

		switch msg.String() {
		case "ctrl+c", "q":
			// Выход из приложения (сборку при необходимости отменяем).
			if a.build.Running() {
				a.build.Cancel()
			}
			return a, tea.Quit

		case "esc":
			// Esc: во время сборки — отмена команды; в диалоге CI —
			// отмена диалога; иначе выход из приложения.
			if a.build.Running() {
				a.build.Cancel()
				return a, nil
			}
			if a.ciDialog {
				a.ciDialog = false
				a.chat.AddSystemMessage("ci: диалог отменён")
				return a, nil
			}
			return a, tea.Quit

		case "tab":
			// Tab — переключение фокуса между сайдбаром и правой панелью
			// (из дерева задач — в правую панель).
			if a.focus == FocusChat {
				a.focus = FocusSidebar
			} else {
				a.focus = FocusChat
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

		// Клавиша «c»: закрыть панель сборки и вернуться в чат.
		if msg.String() == "c" && a.showBuild && !a.build.Running() {
			a.showBuild = false
			return a, nil
		}

		// Клавиша «b»: запуск сборки. Срабатывает на сайдбаре и при
		// открытой панели сборки (в чате буквы уходят в поле ввода).
		if msg.String() == "b" && (a.focus == FocusSidebar || a.showBuild) {
			return a, a.startBuild(defaultBuildCommand())
		}

		// Клавиша «t» на сайдбаре: фокус на дерево задач.
		if msg.String() == "t" && a.focus == FocusSidebar {
			a.focus = FocusTasks
			return a, nil
		}

		// Клавиша «h» на сайдбаре: справка в чате.
		if msg.String() == "h" && a.focus == FocusSidebar {
			a.chat.ClearInput()
			a.chat.AddSystemMessage(helpText())
			return a, nil
		}

		// Команды чата на Enter: диалог CI, «утверждаю», справка,
		// «build [команда]» и «ci [шаги]».
		if a.focus == FocusChat && msg.String() == "enter" {
			input := strings.TrimSpace(a.chat.InputText())

			// Диалог CI/CD: любой следующий ввод — шаги workflow.
			if a.ciDialog {
				a.ciDialog = false
				return a, a.runCIGenerate(input)
			}

			if handled, cmd := a.runTaskCommand(input); handled {
				a.chat.ClearInput()
				return a, cmd
			}

			switch {
			case strings.EqualFold(input, approvalCommand):
				a.approveCurrentStage()
				a.chat.ClearInput()
				return a, nil

			case isHelpCommand(input):
				a.chat.ClearInput()
				a.chat.AddSystemMessage(helpText())
				return a, nil
			}

			if command, ok := parseBuildCommand(input); ok {
				a.chat.ClearInput()
				return a, a.startBuild(command)
			}

			if steps, ok := parseCICommand(input); ok {
				a.chat.ClearInput()
				if steps == "" {
					// «ci» без аргументов — диалог выбора команд.
					a.ciDialog = true
					a.chat.AddSystemMessage(ciDialogPrompt)
					return a, nil
				}
				return a, a.runCIGenerate(steps)
			}
		}
	}

	// Остальные клавиши передаём чат-панели, если она в фокусе
	// (ввод текста сообщений). При открытой панели сборки ввод
	// не нужен — клавиши игнорируются.
	if a.focus == FocusChat && !a.showBuild {
		var cmd tea.Cmd
		a.chat, cmd = a.chat.Update(msg)
		return a, cmd
	}

	return a, nil
}

// View — отрисовка интерфейса: сайдбар слева, справа чат или
// code_view панель сборки (если открыта).
func (a *App) View() string {
	// Сайдбар занимает фиксированную ширину, остальное место — правой панели.
	// Статусы этапов берутся из Stage Manager и показываются иконками.
	sidebarView := a.sidebar.WithExtra(a.tasksSection()).View(
		a.currentStageIndex,
		a.focus == FocusSidebar,
		a.stageManager.Statuses(),
	)

	rightWidth := a.width - SidebarWidth - 2 // сайдбар + рамка/разделитель
	if rightWidth < 10 {
		rightWidth = 10
	}

	// Правая панель: build при открытой сборке, иначе чат.
	var rightView string
	if a.showBuild {
		rightView = a.build.View(rightWidth, a.height, a.focus == FocusChat)
	} else {
		rightView = a.chat.View(a.CurrentStage(), rightWidth, a.height, a.focus == FocusChat)
	}

	// Соединяем панели горизонтально.
	body := lipgloss.JoinHorizontal(lipgloss.Top, sidebarView, rightView)

	return appStyle.Width(a.width).Height(a.height).Render(body)
}
