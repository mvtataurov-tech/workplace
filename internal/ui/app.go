// Package ui содержит компоненты пользовательского интерфейса
// TUI-приложения workplace: корневой компонент, сайдбар этапов,
// чат-панель с интеграцией LLM и Stage Manager, code_view панель
// сборки (Shell Runner) и генерацию CI/CD workflow.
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
	// хранилище — выбор и предупреждения (пустая БД + legacy .md, битый
	// файл БД) инкапсулированы в app.InitTaskStore. Ветки — через git.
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

	// Название этапа из UI («Epic») → доменный Stage («epic»).\n\tstage, err := domain.ParseStage(a.CurrentStage())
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

	// Успех: блокировка и кнопки прошлого вердикта сбрасываются для\n\t// следующего этапа; зелёный вердикт — в блок валидации чата.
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
