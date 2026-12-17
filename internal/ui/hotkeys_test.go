package ui

import (
	"errors"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	workapp "github.com/mvtataurov-tech/workplace/internal/app"
	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/storage"
)

// fakeGit — заглушка git: запоминает коммиты и отдаёт заданную ветку.
type fakeGit struct {
	commits []string
	branch  string
	err     error
}

func (f *fakeGit) Commit(message string, _ []string) error {
	f.commits = append(f.commits, message)
	return nil
}

func (f *fakeGit) GetCurrentBranch() (string, error) { return f.branch, f.err }

// configuredClient — мок LLM, сообщающий модель через Config().
type configuredClient struct{ mockLLMClient }

func (*configuredClient) Config() llm.Config { return llm.Config{Model: "gpt-test"} }

// newHotkeyApp создаёт приложение с изолированными хранилищем, git и
// раннером сборки — тесты не трогают репозиторий и .workplace/.
func newHotkeyApp(t *testing.T, cfg Config) (*App, *storage.FileStore, *fakeGit) {
	t.Helper()
	t.Cleanup(func() { ApplyTheme(DarkTheme) })

	app := NewAppWithConfig(&configuredClient{}, cfg)
	store := storage.NewFileStore(t.TempDir())
	git := &fakeGit{branch: "main"}

	app.artifacts = store
	app.branchSrc = git
	app.stageManager = workapp.NewStageManager(store, git)
	app.build = NewBuildModel(&fakeShellRunner{stdout: []string{"ok"}})
	app.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	return app, store, git
}

func key(s string) tea.KeyMsg {
	switch s {
	case "ctrl+s":
		return tea.KeyMsg{Type: tea.KeyCtrlS}
	case "ctrl+b":
		return tea.KeyMsg{Type: tea.KeyCtrlB}
	case "ctrl+l":
		return tea.KeyMsg{Type: tea.KeyCtrlL}
	case "ctrl+r":
		return tea.KeyMsg{Type: tea.KeyCtrlR}
	case "ctrl+t":
		return tea.KeyMsg{Type: tea.KeyCtrlT}
	case "ctrl+j":
		return tea.KeyMsg{Type: tea.KeyCtrlJ}
	case "ctrl+k":
		return tea.KeyMsg{Type: tea.KeyCtrlK}
	case "esc":
		return tea.KeyMsg{Type: tea.KeyEsc}
	case "enter":
		return tea.KeyMsg{Type: tea.KeyEnter}
	case "up":
		return tea.KeyMsg{Type: tea.KeyUp}
	}
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)}
}

// press отправляет клавишу и возвращает команду.
func press(app *App, k string) tea.Cmd {
	_, cmd := app.Update(key(k))
	return cmd
}

// llmReply имитирует завершённый ответ LLM.
func llmReply(app *App, text string) {
	app.Update(llmChunkMsg{chunk: llm.StreamChunk{Content: text}})
	app.Update(llmChunkMsg{chunk: llm.StreamChunk{Done: true}})
}

func isQuit(cmd tea.Cmd) bool {
	if cmd == nil {
		return false
	}
	_, ok := cmd().(tea.QuitMsg)
	return ok
}

// --- Сохранение (Ctrl+S) и индикатор ---------------------------------------

func TestHotkeySaveCreatesArtifact(t *testing.T) {
	app, store, _ := newHotkeyApp(t, DefaultConfig())

	llmReply(app, "# Эпик\nОписание")
	assert.True(t, app.dirty, "ответ LLM — несохранённое изменение")
	assert.Contains(t, app.View(), "● не сохранено")

	press(app, "ctrl+s")

	saved, err := store.Load("epic_001")
	require.NoError(t, err)
	assert.Equal(t, "# Эпик\nОписание", saved.Content)
	assert.Equal(t, domain.Draft, saved.Status)
	assert.Equal(t, domain.Epic, saved.Type)

	assert.False(t, app.dirty)
	assert.Contains(t, app.View(), "✓ сохранено")
	assert.Contains(t, lastSystemMessage(app), "epic_001")
}

func TestHotkeySaveUpdatesExistingArtifact(t *testing.T) {
	app, store, _ := newHotkeyApp(t, DefaultConfig())
	require.NoError(t, store.Save(&domain.Artifact{
		ID: "epic_042", Type: domain.Epic, Title: "Мой эпик", Status: domain.Review, Content: "старое",
	}))

	llmReply(app, "новое")
	press(app, "ctrl+s")

	got, err := store.Load("epic_042")
	require.NoError(t, err)
	assert.Equal(t, "новое", got.Content)
	assert.Equal(t, "Мой эпик", got.Title)
	assert.Equal(t, domain.Review, got.Status, "статус и заголовок сохраняются")

	list, err := store.ListByStage(domain.StageEpic)
	require.NoError(t, err)
	assert.Len(t, list, 1, "новый файл не создаётся")
}

func TestHotkeySaveStageSpecificType(t *testing.T) {
	app, store, _ := newHotkeyApp(t, DefaultConfig())
	app.NextStage() // Requirements

	llmReply(app, "требования")
	press(app, "ctrl+s")

	list, err := store.ListByStage(domain.StageRequirements)
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Equal(t, domain.Requirement, list[0].Type)
}

func TestHotkeySaveNothingToSave(t *testing.T) {
	app, store, _ := newHotkeyApp(t, DefaultConfig())

	press(app, "ctrl+s")

	list, _ := store.ListByStage(domain.StageEpic)
	assert.Empty(t, list)
	assert.Contains(t, lastSystemMessage(app), "Сохранять нечего")
}

func TestHotkeySaveStageWithoutArtifacts(t *testing.T) {
	app, _, _ := newHotkeyApp(t, DefaultConfig())
	app.currentStageIndex = 5 // Implementation

	llmReply(app, "код")
	press(app, "ctrl+s")

	assert.Contains(t, lastSystemMessage(app), "нет артефактов")
	assert.True(t, app.dirty, "несохранённое остаётся несохранённым")
}

func TestHotkeySaveError(t *testing.T) {
	app, _, _ := newHotkeyApp(t, DefaultConfig())
	app.artifacts = failingSaver{}

	llmReply(app, "ответ")
	press(app, "ctrl+s")

	assert.Contains(t, lastSystemMessage(app), "Ошибка сохранения")
	assert.True(t, app.dirty)
}

type failingSaver struct{}

func (failingSaver) Save(*domain.Artifact) error { return errors.New("диск полон") }
func (failingSaver) ListByStage(domain.Stage) ([]*domain.Artifact, error) {
	return nil, nil
}

// --- Утверждение, трекер, чат ----------------------------------------------

func TestHotkeyApprove(t *testing.T) {
	for _, k := range []string{"ctrl+j"} { // ctrl+enter в терминале приходит как ctrl+j
		app, _, git := newHotkeyApp(t, DefaultConfig())

		press(app, k)

		assert.Equal(t, []string{"Approve epic"}, git.commits, k)
		assert.Contains(t, lastSystemMessage(app), "утверждён")
	}
}

func TestHotkeyApproveDoesNotFireOnPlainEnter(t *testing.T) {
	app, _, git := newHotkeyApp(t, DefaultConfig())
	app.focus = FocusSidebar

	press(app, "enter")

	assert.Empty(t, git.commits)
}

func TestHotkeyTaskTracker(t *testing.T) {
	app, _, _ := newHotkeyApp(t, DefaultConfig())

	press(app, "ctrl+b")
	assert.Equal(t, FocusTasks, app.focus)

	press(app, "ctrl+b")
	assert.Equal(t, FocusSidebar, app.focus)

	// Из чата Ctrl+B тоже открывает трекер (ввод текста не мешает).
	app.focus = FocusChat
	press(app, "ctrl+b")
	assert.Equal(t, FocusTasks, app.focus)
}

func TestHotkeyClearChat(t *testing.T) {
	app, _, _ := newHotkeyApp(t, DefaultConfig())
	app.chat.AddSystemMessage("один")
	app.chat.AddSystemMessage("два")
	llmReply(app, "ответ")

	press(app, "ctrl+l")

	assert.Empty(t, app.chat.messages)
	assert.Empty(t, app.chat.LastReply())
	assert.False(t, app.dirty)
	assert.Equal(t, "чат очищен", app.notice)
}

func TestHotkeyClearChatRefusedWhileLoading(t *testing.T) {
	app, _, _ := newHotkeyApp(t, DefaultConfig())
	app.chat.AddSystemMessage("один")
	app.chat.loading = true

	press(app, "ctrl+l")

	assert.Len(t, app.chat.messages, 1)
	assert.Contains(t, app.notice, "нельзя")
}

// --- Сборка (Ctrl+R) -------------------------------------------------------

func TestHotkeyRebuildUsesLastCommand(t *testing.T) {
	app, _, _ := newHotkeyApp(t, DefaultConfig())
	app.startBuild("go test ./...")
	app.build = NewBuildModel(&fakeShellRunner{}) // сборка завершена, панель пуста
	app.showBuild = false

	cmd := press(app, "ctrl+r")

	assert.NotNil(t, cmd)
	assert.True(t, app.showBuild)
	assert.Equal(t, "go test ./...", app.build.Command())
	assert.True(t, app.build.Running())
}

func TestHotkeyRebuildDefaultCommand(t *testing.T) {
	t.Setenv("WORKPLACE_BUILD_CMD", "")
	app, _, _ := newHotkeyApp(t, DefaultConfig())

	press(app, "ctrl+r")

	assert.Equal(t, DefaultBuildCommand, app.build.Command())
}

func TestHotkeyRebuildWhileRunningRestarts(t *testing.T) {
	app, _, _ := newHotkeyApp(t, DefaultConfig())
	app.startBuild("make all")
	require.True(t, app.build.Running())

	cmd := press(app, "ctrl+r")
	assert.Nil(t, cmd, "пока старая сборка не завершилась, новая не стартует")
	assert.True(t, app.rebuildPending)

	// Старая сборка завершилась (отмена) — стартует новая.
	_, cmd = app.Update(buildDoneMsg{err: errors.New("canceled")})
	assert.NotNil(t, cmd)
	assert.False(t, app.rebuildPending)
	assert.True(t, app.build.Running())
	assert.Equal(t, "make all", app.build.Command())
}

// --- Справка и Esc ----------------------------------------------------------

func TestHotkeyHelpOpensAndEscCloses(t *testing.T) {
	app, _, _ := newHotkeyApp(t, DefaultConfig())

	press(app, "?")
	require.True(t, app.showHelp)

	view := app.View()
	assert.Contains(t, view, "Горячие клавиши")
	assert.Contains(t, view, "ctrl+s")
	assert.Contains(t, view, "Текущий этап: Epic")
	assert.Contains(t, view, "/deploy")

	cmd := press(app, "esc")
	assert.False(t, app.showHelp)
	assert.False(t, isQuit(cmd), "Esc закрывает окно, а не выходит")
	assert.NotContains(t, app.View(), "Горячие клавиши")

	// Вторым Esc — выход.
	assert.True(t, isQuit(press(app, "esc")))
}

func TestHotkeyHelpToggleAndSwallowsKeys(t *testing.T) {
	app, _, _ := newHotkeyApp(t, DefaultConfig())
	app.focus = FocusChat

	press(app, "?")
	require.True(t, app.showHelp)

	// Клавиши не проходят «сквозь» окно: ни выход, ни ввод, ни сохранение.
	assert.False(t, isQuit(press(app, "q")))
	press(app, "x")
	assert.Empty(t, app.chat.InputText())
	press(app, "ctrl+l")
	assert.True(t, app.showHelp)

	press(app, "?")
	assert.False(t, app.showHelp, "повторное нажатие закрывает справку")
}

func TestHotkeyHelpScroll(t *testing.T) {
	app, _, _ := newHotkeyApp(t, DefaultConfig())
	app.Update(tea.WindowSizeMsg{Width: 100, Height: 14})
	press(app, "?")

	before := app.View()
	press(app, "j")
	press(app, "j")
	assert.NotEqual(t, before, app.View())
	press(app, "up")
	press(app, "up")
	press(app, "up")
	assert.Equal(t, before, app.View())
}

func TestHotkeyHelpQuestionMarkInChatTyping(t *testing.T) {
	app, _, _ := newHotkeyApp(t, DefaultConfig())
	app.focus = FocusChat

	// Пустой ввод — «?» открывает справку.
	press(app, "?")
	assert.True(t, app.showHelp)
	press(app, "esc")

	// Непустой ввод — «?» просто символ.
	app.chat.input = "как это работает"
	press(app, "?")
	assert.False(t, app.showHelp)
	assert.Equal(t, "как это работает?", app.chat.InputText())
}

func TestEscQuitsWithoutModal(t *testing.T) {
	app, _, _ := newHotkeyApp(t, DefaultConfig())
	assert.True(t, isQuit(press(app, "esc")))
}

// Раньше буква «q» в чате закрывала приложение.
func TestQInChatIsTypedNotQuit(t *testing.T) {
	app, _, _ := newHotkeyApp(t, DefaultConfig())
	app.focus = FocusChat

	cmd := press(app, "q")

	assert.False(t, isQuit(cmd))
	assert.Equal(t, "q", app.chat.InputText())

	app.focus = FocusSidebar
	assert.True(t, isQuit(press(app, "q")), "на сайдбаре q по-прежнему выход")
}

// --- Настройка клавиш и тем -------------------------------------------------

func TestCustomKeymapHotkeys(t *testing.T) {
	cfg := DefaultConfig()
	km, err := cfg.Keymap.WithOverrides(map[string]string{"save": "ctrl+k"})
	require.NoError(t, err)
	cfg.Keymap = km

	app, store, _ := newHotkeyApp(t, cfg)
	llmReply(app, "текст")

	press(app, "ctrl+s") // старая клавиша больше не работает
	assert.True(t, app.dirty)

	press(app, "ctrl+k")
	assert.False(t, app.dirty)
	_, err = store.Load("epic_001")
	assert.NoError(t, err)
}

func TestCustomCloseKey(t *testing.T) {
	cfg := DefaultConfig()
	km, err := cfg.Keymap.WithOverrides(map[string]string{"close": "ctrl+k"})
	require.NoError(t, err)
	cfg.Keymap = km
	app, _, _ := newHotkeyApp(t, cfg)

	press(app, "?")
	press(app, "esc")
	assert.True(t, app.showHelp, "esc больше не закрывает окно")
	press(app, "ctrl+k")
	assert.False(t, app.showHelp)
}

func TestHotkeyThemeSwitch(t *testing.T) {
	app, _, _ := newHotkeyApp(t, DefaultConfig())
	assert.Equal(t, "dark", CurrentTheme().Name)

	press(app, "ctrl+t")
	assert.Equal(t, "light", CurrentTheme().Name)
	assert.Contains(t, app.View(), "тема: light")

	press(app, "ctrl+t")
	assert.Equal(t, "high-contrast", CurrentTheme().Name)
	press(app, "ctrl+t")
	assert.Equal(t, "dark", CurrentTheme().Name)
}

func TestThemeFromConfigApplied(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Theme = HighContrastTheme
	newHotkeyApp(t, cfg)

	assert.Equal(t, "high-contrast", CurrentTheme().Name)
	assert.Equal(t, HighContrastTheme.Accent, accentColor)
}

// --- Команды чата ------------------------------------------------------------

func TestSlashApprove(t *testing.T) {
	app, _, git := newHotkeyApp(t, DefaultConfig())

	sendChat(t, app, "/approve")

	assert.Equal(t, []string{"Approve epic"}, git.commits)
	assert.Empty(t, app.chat.InputText())
}

func TestSlashBuild(t *testing.T) {
	app, _, _ := newHotkeyApp(t, DefaultConfig())

	sendChat(t, app, "/build go vet ./...")

	assert.True(t, app.showBuild)
	assert.Equal(t, "go vet ./...", app.build.Command())
	assert.Equal(t, "go vet ./...", app.lastBuildCmd)
}

func TestSlashDeploy(t *testing.T) {
	t.Setenv(deployCommandEnv, "")
	app, _, _ := newHotkeyApp(t, DefaultConfig())

	// Команда не задана — понятное сообщение, сборка не стартует.
	sendChat(t, app, "/deploy")
	assert.False(t, app.build.Running())
	assert.Contains(t, lastSystemMessage(app), deployCommandEnv)

	// Явная команда запускается, но не запоминается для Ctrl+R.
	sendChat(t, app, "/deploy ./deploy.sh prod")
	assert.True(t, app.build.Running())
	assert.Equal(t, "./deploy.sh prod", app.build.Command())
	assert.Empty(t, app.lastBuildCmd)
}

func TestSlashDeployFromEnv(t *testing.T) {
	t.Setenv(deployCommandEnv, "make deploy")
	app, _, _ := newHotkeyApp(t, DefaultConfig())

	sendChat(t, app, "/deploy")

	assert.Equal(t, "make deploy", app.build.Command())
}

func TestSlashThemeClearHelp(t *testing.T) {
	app, _, _ := newHotkeyApp(t, DefaultConfig())

	sendChat(t, app, "/theme light")
	assert.Equal(t, "light", CurrentTheme().Name)

	sendChat(t, app, "/theme")
	assert.Equal(t, "high-contrast", CurrentTheme().Name)

	sendChat(t, app, "/theme neon")
	assert.Equal(t, "high-contrast", CurrentTheme().Name)
	assert.Contains(t, lastSystemMessage(app), "neon")

	app.focus = FocusChat
	sendChat(t, app, "/clear")
	assert.Empty(t, app.chat.messages)

	sendChat(t, app, "/help")
	assert.True(t, app.showHelp)
}

func TestSlashUnknownIsRegularMessage(t *testing.T) {
	cmd, ok := parseSlashCommand("/usr/bin/ls")
	require.True(t, ok)
	app, _, _ := newHotkeyApp(t, DefaultConfig())
	handled, _ := app.runSlashCommand("/" + cmd.name)
	assert.False(t, handled)

	_, ok = parseSlashCommand("/")
	assert.False(t, ok)
	_, ok = parseSlashCommand("привет")
	assert.False(t, ok)
}

// --- Индикаторы статус-бара ---------------------------------------------------

func TestStatusBarShowsBranchAndModel(t *testing.T) {
	app, _, git := newHotkeyApp(t, DefaultConfig())
	git.branch = "feature/story_001"

	// Ветка определяется командой Init/тика и приходит сообщением.
	cmd := app.refreshBranchCmd()
	require.NotNil(t, cmd)
	app.Update(cmd())

	view := app.View()
	lines := strings.Split(view, "\n")
	last := lines[len(lines)-1]
	assert.Contains(t, last, "feature/story_001")
	assert.Contains(t, last, "gpt-test")
	assert.Contains(t, last, "тема: dark")
	assert.Contains(t, last, "✓ сохранено")
}

func TestBranchUnavailable(t *testing.T) {
	app, _, git := newHotkeyApp(t, DefaultConfig())
	git.err = errors.New("not a git repository")

	app.Update(app.refreshBranchCmd()())

	assert.Empty(t, app.branch)
	assert.Contains(t, app.View(), "⎇ —")
}

func TestInitStartsBranchRefresh(t *testing.T) {
	app, _, _ := newHotkeyApp(t, DefaultConfig())
	assert.NotNil(t, app.Init())

	_, cmd := app.Update(branchTickMsg{})
	assert.NotNil(t, cmd, "тик планирует обновление и следующий тик")
}

func TestNoticeClearedOnNextKey(t *testing.T) {
	app, _, _ := newHotkeyApp(t, DefaultConfig())
	press(app, "ctrl+t")
	assert.NotEmpty(t, app.notice)

	press(app, "down")
	assert.Empty(t, app.notice)
}

func TestViewStatusBarAtBottom(t *testing.T) {
	app, _, _ := newHotkeyApp(t, DefaultConfig())

	lines := strings.Split(app.View(), "\n")
	assert.Contains(t, lines[len(lines)-1], "модель:")
	assert.LessOrEqual(t, len(lines), 40, "вместе со статус-баром не выше терминала")
}
