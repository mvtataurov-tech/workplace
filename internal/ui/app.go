// Package ui содержит компоненты пользовательского интерфейса
// TUI-приложения workplace: корневой компонент, сайдбар этапов,
// чат-панель с интеграцией LLM и Stage Manager, code_view панель
// сборки (Shell Runner), генерация CI/CD workflow и панель AI-агента.
package ui

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	workapp "github.com/mvtataurov-tech/workplace/internal/app"
	"github.com/mvtataurov-tech/workplace/internal/app/agent"
	"github.com/mvtataurov-tech/workplace/internal/domain"
	gitmanager "github.com/mvtataurov-tech/workplace/internal/infrastructure/git"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/mcp"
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
	gateway      gatewayClient          // MCP-шлюз (nil — не настроен)

	keymap    Keymap     // горячие клавиши (настраиваются через конфиг)
	help      *HelpPanel // модальная справка
	showHelp  bool       // справка открыта
	artifacts artifactSaver
	branchSrc branchProvider
	branch    string                     // текущая ветка Git (кэш для статус-бара)
	model     string                     // модель LLM для статус-бара
	dirty     bool                       // есть несохранённый ответ LLM
	notice    string                     // кратковременное сообщение в статус-баре
	cacheSync *workapp.ArtifactCacheSync // инвалидация кэша LLM при изменении артефактов

	// ИИ-Архитектор и Валидатор: вердикт StageValidator управляет
	// блокировкой утверждения этапа («ведение за руку»).
	canApprove       bool                     // разрешено ли утверждение этапа
	suggestedActions []domain.SuggestedAction // кнопки-действия из вердикта ИИ
	selectedAction   int                      // индекс выбранной кнопки (←/→)
	validator        workapp.StageValidator   // валидатор этапов (/validate)

	lastBuildCmd   string // последняя команда сборки (для перезапуска)
	rebuildPending bool   // после отмены текущей сборки запустить новую
	streamTicking  bool   // запущен ли таймер перерисовки индикатора стриминга
	replies        int    // сколько ответов LLM уже учтено как «несохранённые»

	// AI-агент (AGENT-UI): панель вывода, активный запуск и раннер.
	agentPanel  AgentPanel   // панель агента (AGENT-UI-02)
	showAgent   bool         // показывать панель агента вместо чата
	agentRun    *AgentRun    // активный запуск агента (nil — не запущен)
	agentRunner *AgentRunner // раннер агента (создаётся в NewAppWithConfig)
}

// artifactSaver — хранилище артефактов, необходимое для сохранения (Ctrl+S).
// storage.FileStore его удовлетворяет.
type artifactSaver interface {
	Save(artifact *domain.Artifact) error
	ListByStage(stage domain.Stage) ([]*domain.Artifact, error)
}

// branchProvider — источник имени текущей ветки (git.GitManager).
type branchProvider interface {
	GetCurrentBranch() (string, error)
}

// branchMsg — результат асинхронного определения текущей ветки.
type branchMsg struct{ branch string }

// branchTickMsg — периодическое обновление ветки в статус-баре.
type branchTickMsg struct{}

// branchRefreshInterval — период обновления ветки (её могут менять извне).
const branchRefreshInterval = 10 * time.Second

// deployCommandEnv — переменная окружения с командой деплоя.
const deployCommandEnv = "WORKPLACE_DEPLOY_CMD"

// NewApp создаёт приложение с LLM-клиентом и настройками интерфейса из
// конфигурации по умолчанию: LLM — из переменных окружения
// WORKPLACE_LLM_ENDPOINT / WORKPLACE_LLM_API_KEY / WORKPLACE_LLM_MODEL,
// тема и горячие клавиши — из .workplace/config.yaml (если файл есть).
// Ошибки конфига не фатальны: применяются значения по умолчанию,
// а причина показывается в чате.
func NewApp() *App {
	cfg, _ := llm.LoadConfig("")
	uiCfg, cfgErr := LoadConfig(DefaultConfigPath)

	project, warns := llm.OpenDefaultProject()
	client, projErr := project.NewClient(cfg)
	if projErr != nil {
		warns = append(warns, projErr)
	}

	a := NewAppWithConfig(client, uiCfg)
	for _, w := range warns {
		a.ShowWarning(w.Error())
	}
	if cfgErr != nil {
		a.chat.AddSystemMessage("⚠ Конфиг интерфейса: " + cfgErr.Error())
	}
	return a
}

// ShowWarning показывает предупреждение (например, ошибку конфигурации) в чате.
func (a *App) ShowWarning(text string) {
	a.chat.AddSystemMessage("⚠ " + text)
}

// NewAppWithClient создаёт приложение с указанным LLM-клиентом и
// настройками интерфейса по умолчанию (тёмная тема, стандартные клавиши).
func NewAppWithClient(client llm.LLMProvider) *App {
	return NewAppWithConfig(client, DefaultConfig())
}

// NewAppWithConfig создаёт приложение с LLM-клиентом и настройками
// интерфейса: применяет тему и раскладку клавиш из cfg.
func NewAppWithConfig(client llm.LLMProvider, cfg Config) *App {
	ApplyTheme(cfg.Theme)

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
		focus:  FocusSidebar, // по умолчанию фокус на сайдбаре
		keymap: cfg.Keymap,
	}
	a.help = NewHelpPanel(cfg.Keymap)

	// Модель LLM для статус-бара: клиент с Config() сообщает её сам.
	if c, ok := client.(interface{ Config() llm.Config }); ok {
		a.model = c.Config().Model
	}
	a.sidebar = NewSidebar(a.stages)
	a.chat = NewChatPanel(client)

	// Ожидаемый размер ответа (для прогресс-бара) и точный подсчёт токенов.
	if c, ok := client.(interface{ Config() llm.Config }); ok {
		a.chat.SetMaxTokens(c.Config().MaxTokens)
		a.chat.SetStreamUsage(c.Config().StreamUsage)
	}
	switch strings.ToLower(os.Getenv(EnvStreamUsage)) {
	case "1", "true", "yes":
		a.chat.SetStreamUsage(true)
	}

	// Shell Runner для панели сборки: стандартный раннер с таймаутом.
	a.build = NewBuildModel(shell.NewShellRunner())

	// AI-агент (AGENT-UI): раннер с LLM-клиентом приложения и панель вывода.
	// Настройки интерфейса — из секции agent.ui config.yaml (ошибки не фатальны).
	a.agentPanel = NewAgentPanel()
	a.agentRunner = NewAgentRunner(client, nil, agent.AgentConfig{})
	a.agentRunner.SetWorkDir(".")
	a.agentRunner.SetStore(agent.NewSessionStore("."))
	if uicfg, err := agent.LoadAgentUIConfig(agent.DefaultUIConfigPath); err == nil {
		a.agentPanel.SetShowThoughts(uicfg.TUI.ShowThoughts)
		a.agentPanel.SetShowToolCalls(uicfg.TUI.ShowToolCalls)
		a.agentRunner.SetSound(uicfg.TUI.SoundNotification)
		if uicfg.Notifications.Enabled && strings.TrimSpace(uicfg.Notifications.WebhookURL) != "" {
			a.agentRunner.SetNotifier(agent.NewNotifier(uicfg.Notifications.WebhookURL))
		}
	}

	// Stage Manager и CI-генератор: артефакты в .workplace/, git-репозиторий —
	// текущая директория запуска (корень проекта).
	gitMgr := gitmanager.NewGitManager(".")
	fileStore := storage.NewFileStore(storage.DefaultDir)
	a.artifacts = fileStore
	a.branchSrc = gitMgr
	a.stageManager = workapp.NewStageManager(fileStore, gitMgr)

	// ИИ-Архитектор и Валидатор: утверждение ТЕКУЩЕГО этапа сначала проходит
	// валидацию QwenValidator (fail-closed); /validate перепроверяет этап без
	// побочных эффектов. До первой проверки утверждение разрешено.
	a.validator = workapp.NewQwenValidator(client)
	a.stageManager.SetStageValidator(a.validator)
	a.canApprove = true

	// MCP: если в config.yaml включена Jira, истории создаются в ней при
	// утверждении этапа Stories. Неверная настройка не мешает запуску.
	mcpLog := mcp.FileLogger(mcp.DefaultLogPath)
	mcpReg, _ := mcp.LoadRegistry(llm.DefaultProjectConfigPath)
	if mcpReg != nil {
		if tools, ok := mcpReg.Tools(); ok {
			a.stageManager.SetApprovalHook(workapp.NewStoryExporter(fileStore, tools, mcpLog).OnApproved)
		}
	}

	if gw, ok := mcpReg.Gateway(); ok {
		a.SetGateway(gw)
	}

	// Кэш ответов LLM зависит от артефактов: изменились — запись устарела.
	a.cacheSync = workapp.NewArtifactCacheSync(fileStore, llm.CacheOf(client))
	a.chat.SetBeforeSend(a.syncCache)
	a.chat.SetCacheTags(func() []string {
		if stage, err := domain.ParseStage(a.CurrentStage()); err == nil {
			return []string{workapp.StageTag(stage)}
		}
		return nil
	})
	a.ciGenerator = workapp.NewCICDGenerator(gitMgr)

	// Таск-трекер: SQLite (.workplace/tasks.db) с fallback на файловое
	// хранилище — выбор стора и предупреждения (пустая БД + legacy .md-задачи,
	// битый файл БД) инкапсулированы в app.InitTaskStore. Ветки — через git.
	// Корень дерева — первый эпик из хранилища артефактов.
	a.tasks = NewTaskTracker()
	taskStore, storeWarns := workapp.InitTaskStore(storage.DefaultDir)
	for _, w := range storeWarns {
		a.ShowWarning(w.Error())
	}
	taskSvc := workapp.NewTaskService(taskStore, gitMgr)
	// Статус истории в трекере — источник истины: каждая смена уходит в Jira.
	// NewStatusSync принимает интерфейс statusStories{LoadStory, SaveStory},
	// который удовлетворяют и SQLiteTaskStore, и файловый TaskStore.
	if mcpReg != nil {
		if jira, ok := mcpReg.Jira(); ok {
			taskSvc.SetStatusHook(workapp.NewStatusSync(taskStore, fileStore, jira, mcpLog).OnStatusChanged)
		}
	}
	if epics, err := storage.NewFileStore(storage.DefaultDir).ListByStage(domain.StageEpic); err == nil && len(epics) > 0 {
		taskSvc.SetEpic(epics[0].ID, epics[0].Title)
	}
	a.SetTaskService(taskSvc)

	return a
}

// Init — обязательный метод интерфейса tea.Model.
func (a *App) Init() tea.Cmd {
	// Определяем текущую ветку и запускаем периодическое обновление.
	return tea.Batch(a.refreshBranchCmd(), branchTick())
}

// branchTick — команда-таймер следующего обновления ветки.
func branchTick() tea.Cmd {
	return tea.Tick(branchRefreshInterval, func(time.Time) tea.Msg { return branchTickMsg{} })
}

// refreshBranchCmd асинхронно определяет текущую ветку Git
// (git вызывается не в View, а в команде bubbletea).
func (a *App) refreshBranchCmd() tea.Cmd {
	src := a.branchSrc
	if src == nil {
		return nil
	}
	return func() tea.Msg {
		branch, err := src.GetCurrentBranch()
		if err != nil {
			branch = "" // не репозиторий или git недоступен
		}
		return branchMsg{branch: branch}
	}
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
	if command = strings.TrimSpace(command); command != "" {
		a.lastBuildCmd = command // для перезапуска горячей клавишей
	}
	return a.build.Start(command, ".")
}

// runCIGenerate генерирует GitHub Actions workflow из ввода диалога:
// пустой ввод — стандартный Go-конфигурация, иначе шаги разбираются
// ParseCISteps. Результат (путь к файлу или ошибка) показывается в чате.
func (a *App) runCIGenerate(input string) tea.Cmd {
	cfg := workapp.DefaultCIConfig()

	if input = strings.TrimSpace(input); input != "" {
		steps, err := workapp.ParseCISteps(input)
		if err != nil || len(steps) == 0 {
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
//
// «Ведение за руку»: если этап не прошёл ИИ-валидацию (canApprove == false),
// утверждение блокируется с подсказкой; если Stage Manager вернул
// ValidationFailedError, вердикт сохраняется (блок валидации + кнопки-действия)
// и утверждение блокируется до выполнения рекомендаций.
func (a *App) approveCurrentStage() {
	// Блокировка «ведения за руку»: ИИ-валидация не пройдена.
	if !a.canApprove {
		a.chat.AddSystemMessage("⚠ " + approvalBlockedNotice +
			". Выполните рекомендации ИИ (/fix N) и запустите /validate")
		return
	}

	// Название этапа из UI («Epic») → доменный Stage («epic»).
	stage, err := domain.ParseStage(a.CurrentStage())
	if err != nil {
		a.chat.AddSystemMessage("⚠ Ошибка утверждения: " + err.Error())
		return
	}

	// Переход этапа.
	if err := a.stageManager.Transition(stage, domain.Approved); err != nil {
		// ИИ-валидатор завернул этап: показываем вердикт и кнопки-действия.
		var vfe *workapp.ValidationFailedError
		if errors.As(err, &vfe) && vfe.Result != nil {
			a.applyValidationResult(vfe.Stage, vfe.Result)
			return
		}
		a.chat.AddSystemMessage("⚠ Ошибка утверждения этапа: " + err.Error())
		return
	}

	// Успех: блокировка и кнопки прошлого вердикта сбрасываются для
	// следующего этапа; зелёный вердикт — в блок валидации чата.
	a.canApprove = true
	a.suggestedActions = nil
	a.selectedAction = 0
	if v := a.stageManager.LastValidation(); v != nil {
		a.chat.AddValidation(ValidationMessage{Stage: string(stage), Result: *v})
	}

	message := fmt.Sprintf("✓ Этап «%s» утверждён", stage)
	if a.currentStageIndex < len(a.stages)-1 {
		message += fmt.Sprintf(" → %s", a.stages[a.currentStageIndex+1])
	}
	a.chat.AddSystemMessage(message)
}

// Update — обработка сообщений bubbletea (клавиши, размеры окна,
// фрагменты потокового ответа LLM, строки вывода сборки и события агента).
func (a *App) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		// Запомнили размеры терминала для корректной отрисовки.
		a.width, a.height = msg.Width, msg.Height
		return a, nil

	case buildLineMsg, buildDoneMsg:
		// Сообщения панели сборки обрабатываются независимо от фокуса,
		// чтобы стриминг продолжался при переключении на сайдбар.
		if !a.showBuild {
			return a, nil
		}
		var cmd tea.Cmd
		a.build, cmd = a.build.Update(msg)

		// Перезапуск (Ctrl+R) во время сборки: старая завершилась — стартуем новую.
		if _, done := msg.(buildDoneMsg); done && a.rebuildPending {
			a.rebuildPending = false
			return a, a.startBuild(a.lastBuildCommand())
		}
		return a, cmd

	case llmChunkMsg:
		// Фрагмент ответа LLM обрабатывается независимо от фокуса,
		// чтобы стриминг продолжался даже если пользователь
		// переключился на сайдбар.
		var cmd tea.Cmd
		a.chat, cmd = a.chat.Update(msg)

		// Завершённый ответ — несохранённое изменение до Ctrl+S.
		if a.chat.replies != a.replies {
			a.replies = a.chat.replies
			a.dirty = true
		}
		return a, a.withStreamTick(cmd)

	case streamTickMsg:
		// Перерисовка индикатора: таймер живёт, пока идёт запрос.
		if a.chat.IsStreaming() {
			return a, streamTick()
		}
		a.streamTicking = false
		return a, nil

	case branchMsg:
		a.branch = msg.branch
		return a, nil

	case branchTickMsg:
		return a, tea.Batch(a.refreshBranchCmd(), branchTick())

	case gatewayMsg:
		a.handleGateway(msg)
		return a, nil

	case taskSyncMsg:
		a.handleTaskSync(msg)
		return a, a.refreshBranchCmd()

	case validationMsg:
		// Результат асинхронной ИИ-валидации (/validate): вердикт
		// становится блоком валидации и управляет canApprove.
		if msg.err != nil {
			a.chat.AddSystemMessage("⚠ Ошибка ИИ-валидации: " + msg.err.Error())
			return a, nil
		}
		a.applyValidationResult(msg.stage, msg.result)
		if msg.result != nil && msg.result.StagePassed {
			a.notice = "валидация пройдена ✓"
		}
		return a, nil

	case agentThoughtMsg, agentToolCallMsg, agentToolResultMsg,
		agentApprovalMsg, agentProgressMsg, agentDoneMsg:
		// События AI-агента (AGENT-UI-01/02): обрабатываются независимо
		// от фокуса — стриминг продолжается при переключении на сайдбар.
		var cmd tea.Cmd
		a.agentPanel, cmd = a.agentPanel.Update(msg)
		if _, done := msg.(agentDoneMsg); done {
			a.onAgentFinished()
		} else if line := a.agentPanel.StatusLine(); line != "" {
			a.notice = line
		}
		return a, cmd

	case tea.KeyMsg:
		a.notice = "" // сообщение в статус-баре живёт до следующей клавиши

		// Ctrl+C во время работы агента — отмена через context (AGENT-UI-01);
		// Ctrl+C во время ответа LLM отменяет стриминг, а не выходит.
		if msg.String() == "ctrl+c" && a.agentPanel.Running() {
			a.cancelAgent()
			return a, nil
		}
		if msg.String() == "ctrl+c" && a.chat.IsStreaming() {
			a.chat.CancelStreaming()
			a.notice = "стриминг отменён"
			return a, nil
		}

		// Модальная справка поглощает все клавиши.
		if a.showHelp {
			return a.handleHelpKey(msg.String())
		}

		// Модальное окно подтверждения операций агента (AGENT-UI-01):
		// Enter/y — Approve, Esc/n — Reject; остальные клавиши поглощаются.
		if a.agentPanel.ApprovalPending() {
			switch msg.String() {
			case "enter", "y":
				a.respondAgentApproval(true)
				return a, nil
			case a.keymap.Close, "escape", "n":
				a.respondAgentApproval(false)
				return a, nil
			}
			return a, nil
		}

		// Настраиваемые горячие клавиши работают в любом фокусе.
		if handled, cmd := a.handleHotkey(msg.String()); handled {
			return a, cmd
		}
		// Фокус на дереве задач: навигация, Enter, синхронизация.
		if a.focus == FocusTasks {
			if handled, cmd := a.handleTaskKey(msg.String()); handled {
				return a, cmd
			}
		}

		switch msg.String() {
		case "ctrl+c", "q":
			// «q» — выход только вне чата, иначе букву нельзя набрать.
			if msg.String() == "q" && a.focus == FocusChat && !a.showBuild {
				break
			}
			// Выход из приложения (сборку при необходимости отменяем).
			if a.build.Running() {
				a.build.Cancel()
			}
			return a, tea.Quit

		case a.keymap.Close:
			// Esc (клавиша close): во время сборки — отмена команды; в диалоге CI —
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

		case "left", "h":
			// ←/→ — выбор кнопки-действия из вердикта ИИ (по кругу).
			a.moveActionSelection(-1)
			return a, nil

		case "right", "l":
			a.moveActionSelection(1)
			return a, nil
		}

		// Клавиша «c»: закрыть панель сборки и вернуться в чат.
		if msg.String() == "c" && a.showBuild && !a.build.Running() {
			a.showBuild = false
			return a, nil
		}

		// Клавиша «c»: закрыть панель агента и вернуться в чат (после завершения).
		if msg.String() == "c" && a.showAgent && !a.agentPanel.Running() {
			a.showAgent = false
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
			a.chat.AddSystemMessage(helpTextFor(a.keymap))
			return a, nil
		}

		// Команды чата на Enter: диалог CI, «утверждаю», справка,
		// «build [команда]», «ci [шаги]» и «agent <задача>».
		if a.focus == FocusChat && msg.String() == "enter" {
			input := strings.TrimSpace(a.chat.InputText())

			// Диалог CI/CD: любой следующий ввод — шаги workflow.
			if a.ciDialog {
				a.ciDialog = false
				return a, a.runCIGenerate(input)
			}

			// Пустой ввод при активных рекомендациях ИИ: Enter нажимает
			// выбранную стрелками кнопку-действие.
			if input == "" && len(a.suggestedActions) > 0 {
				return a, a.runSuggestedAction(a.selectedAction)
			}

			// Команды со слэшем: /approve, /build, /deploy, /theme, /clear, /help.
			if handled, cmd := a.runSlashCommand(input); handled {
				a.chat.ClearInput()
				return a, cmd
			}

			if handled, cmd := a.runGatewayCommand(input); handled {
				a.chat.ClearInput()
				return a, cmd
			}

			if handled, cmd := a.runTaskCommand(input); handled {
				a.chat.ClearInput()
				return a, cmd
			}

			// Команды агента: «agent <задача>», «/agent …», «agent history»,
			// «agent resume <id>» (AGENT-UI-01).
			if acmd, ok := parseAgentCommand(input); ok {
				a.chat.ClearInput()
				return a, a.runAgentCommand(acmd)
			}

			switch {
			case strings.EqualFold(input, approvalCommand):
				a.approveCurrentStage()
				a.chat.ClearInput()
				return a, nil

			case isRetryCommand(input):
				a.chat.ClearInput()
				return a, a.retryLast()

			case isHelpCommand(input):
				a.chat.ClearInput()
				a.chat.AddSystemMessage(helpTextFor(a.keymap))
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
		return a, a.withStreamTick(cmd)
	}

	return a, nil
}

// withStreamTick добавляет к команде таймер перерисовки индикатора,
// если запрос к LLM идёт, а таймер ещё не запущен.
func (a *App) withStreamTick(cmd tea.Cmd) tea.Cmd {
	if a.chat.IsStreaming() && !a.streamTicking {
		a.streamTicking = true
		return tea.Batch(cmd, streamTick())
	}
	return cmd
}

// retryLast повторяет последний прерванный запрос к LLM.
func (a *App) retryLast() tea.Cmd {
	cmd := a.chat.Retry()
	if cmd == nil {
		a.chat.AddSystemMessage("⚠ Нечего повторять: нет прерванного запроса")
		return nil
	}
	return a.withStreamTick(cmd)
}

// View — отрисовка интерфейса: сайдбар слева, справа чат, code_view панель
// сборки или панель агента (если открыта), внизу статус-бар; поверх — модальная
// справка и модалка подтверждения операций агента.
func (a *App) View() string {
	// Нижняя строка занята статус-баром.
	bodyHeight := a.height - 1
	if bodyHeight < 0 {
		bodyHeight = 0
	}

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

	// Правая панель: агент при открытой панели агента, build при открытой
	// сборке, иначе чат.
	var rightView string
	switch {
	case a.showAgent:
		rightView = a.agentPanel.View(rightWidth, bodyHeight, a.focus == FocusChat)
	case a.showBuild:
		rightView = a.build.View(rightWidth, bodyHeight, a.focus == FocusChat)
	default:
		rightView = a.chat.View(a.CurrentStage(), rightWidth, bodyHeight, a.focus == FocusChat)
	}

	// Соединяем панели горизонтально.
	body := lipgloss.JoinHorizontal(lipgloss.Top, sidebarView, rightView)
	if a.showHelp {
		body = lipgloss.Place(a.width, bodyHeight, lipgloss.Center, lipgloss.Center,
			a.help.View(a.width, bodyHeight),
			lipgloss.WithWhitespaceBackground(bgColor))
	}

	// Модальное окно подтверждения операций агента (AGENT-UI-01) поверх всего.
	if req := a.agentPanel.PendingApproval(); req != nil {
		modalWidth := 64
		if a.width-8 < modalWidth {
			modalWidth = max(30, a.width-8)
		}
		body = lipgloss.Place(a.width, bodyHeight, lipgloss.Center, lipgloss.Center,
			RenderAgentApproval(*req, modalWidth),
			lipgloss.WithWhitespaceBackground(bgColor))
	}

	main := appStyle.Width(a.width).Height(bodyHeight).Render(body)

	return lipgloss.JoinVertical(lipgloss.Left, main, a.statusBar())
}

// statusBar отрисовывает статус-бар: ветка, модель, тема, индикатор сохранения.
// Во время работы агента справа показывается его прогресс (AGENT-UI-01).
func (a *App) statusBar() string {
	notice := a.notice
	if notice == "" && a.agentPanel.Running() {
		notice = a.agentPanel.StatusLine()
	}
	return RenderStatusBar(StatusInfo{
		Branch: a.branch,
		Model:  a.model,
		Theme:  CurrentTheme().Name,
		Dirty:  a.dirty,
		Notice: notice,
		Help:   a.keymap.Help,
	}, a.width)
}