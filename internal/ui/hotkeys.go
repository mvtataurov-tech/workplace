package ui

import (
	"fmt"
	"os"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// report показывает результат действия в статус-баре и в чате.
func (a *App) report(text string) {
	a.notice = text
	a.chat.AddSystemMessage(text)
}

// handleHotkey обрабатывает настраиваемые горячие клавиши (кроме закрытия
// окна, которое зависит от контекста). Возвращает true, если клавиша
// обработана и дальше передавать её не нужно.
func (a *App) handleHotkey(key string) (bool, tea.Cmd) {
	action, ok := a.keymap.ActionFor(key)
	if !ok {
		return false, nil
	}

	switch action {
	case ActionSave:
		a.saveCurrentArtifact()
		return true, nil

	case ActionApprove:
		// «Ведение за руку»: этап не прошёл ИИ-валидацию — утверждение
		// заблокировано, показываем тост с рекомендацией.
		if !a.canApprove {
			a.notice = approvalBlockedNotice
			return true, nil
		}
		a.approveCurrentStage()
		a.notice = "этап утверждён"
		return true, a.refreshBranchCmd()

	case ActionTaskTracker:
		if a.tasks == nil {
			return true, nil
		}
		if a.focus == FocusTasks {
			a.focus = FocusSidebar
		} else {
			a.focus = FocusTasks
		}
		return true, nil

	case ActionClearChat:
		if !a.chat.Clear() {
			a.notice = "нельзя очистить чат во время ответа AI"
			return true, nil
		}
		a.dirty = false
		a.notice = "чат очищен"
		return true, nil

	case ActionRebuild:
		return true, a.rebuild()

	case ActionTheme:
		a.setTheme(NextTheme(CurrentTheme()))
		return true, nil

	case ActionHelp:
		// Печатаемый символ (по умолчанию «?») открывает справку, только если
		// не мешает вводу текста: фокус не в чате или строка ввода пуста.
		if a.focus == FocusChat && !a.showBuild && a.chat.InputText() != "" && isPrintableKey(key) {
			return false, nil
		}
		a.openHelp()
		return true, nil
	}
	return false, nil
}

// openHelp открывает модальную справку для текущего этапа.
func (a *App) openHelp() {
	a.help.SetKeymap(a.keymap)
	a.help.SetStage(a.CurrentStage())
	a.help.Reset()
	a.showHelp = true
}

// handleHelpKey обрабатывает клавиши при открытой справке: прокрутка
// и закрытие. Остальные клавиши модальное окно поглощает.
func (a *App) handleHelpKey(key string) (tea.Model, tea.Cmd) {
	switch {
	case key == "ctrl+c":
		return a, tea.Quit
	case a.keymap.Matches(ActionClose, key), a.keymap.Matches(ActionHelp, key):
		a.showHelp = false
	case key == "up" || key == "k":
		a.help.Scroll(-1)
	case key == "down" || key == "j":
		a.help.Scroll(1)
	case key == "pgup":
		a.help.Scroll(-8)
	case key == "pgdown":
		a.help.Scroll(8)
	}
	return a, nil
}

// setTheme применяет тему и сообщает о ней в статус-баре.
func (a *App) setTheme(t Theme) {
	ApplyTheme(t)
	a.notice = "тема: " + t.Name
}

// rebuild перезапускает сборку с последней командой. Если сборка ещё
// идёт, она отменяется и новая стартует сразу после завершения старой.
func (a *App) rebuild() tea.Cmd {
	if a.build.Running() {
		a.rebuildPending = true
		a.build.Cancel()
		a.notice = "сборка перезапускается…"
		return nil
	}
	a.notice = "сборка перезапущена"
	return a.startBuild(a.lastBuildCommand())
}

// lastBuildCommand возвращает команду для перезапуска сборки:
// последнюю запущенную сборку либо команду по умолчанию.
func (a *App) lastBuildCommand() string {
	if a.lastBuildCmd != "" {
		return a.lastBuildCmd
	}
	return defaultBuildCommand()
}

// startDeploy запускает команду деплоя в панели сборки. В отличие от
// сборки команда деплоя не запоминается для перезапуска (Ctrl+R):
// повторный деплой не должен происходить случайно.
func (a *App) startDeploy(command string) tea.Cmd {
	command = strings.TrimSpace(command)
	if command == "" {
		command = strings.TrimSpace(os.Getenv(deployCommandEnv))
	}
	if command == "" {
		a.chat.AddSystemMessage("⚠ Команда деплоя не задана: /deploy <команда> или переменная " + deployCommandEnv)
		return nil
	}
	a.showBuild = true
	return a.build.Start(command, ".")
}

// typeForStage возвращает тип артефакта этапа; false — у этапа нет артефактов
// (Implementation, Build).
func typeForStage(stage domain.Stage) (domain.ArtifactType, bool) {
	for _, t := range domain.AllTypes {
		if s, err := domain.StageForType(t); err == nil && s == stage {
			return t, true
		}
	}
	return "", false
}

// saveCurrentArtifact сохраняет последний ответ AI как артефакт текущего
// этапа: обновляет содержимое первого артефакта этапа (статус и заголовок
// сохраняются) либо создаёт новый черновик.
func (a *App) saveCurrentArtifact() {
	reply := a.chat.LastReply()
	if strings.TrimSpace(reply) == "" {
		a.report("⚠ Сохранять нечего: сначала получите ответ AI")
		return
	}
	if a.artifacts == nil {
		a.report("⚠ Хранилище артефактов недоступно")
		return
	}

	stage, err := domain.ParseStage(a.CurrentStage())
	if err != nil {
		a.report("⚠ Ошибка сохранения: " + err.Error())
		return
	}
	artType, ok := typeForStage(stage)
	if !ok {
		a.report(fmt.Sprintf("⚠ Для этапа «%s» нет артефактов для сохранения", a.CurrentStage()))
		return
	}

	var artifact *domain.Artifact
	existing, err := a.artifacts.ListByStage(stage)
	if err != nil {
		a.report("⚠ Ошибка чтения артефактов: " + err.Error())
		return
	}
	if len(existing) > 0 {
		cp := *existing[0]
		artifact = &cp
		artifact.Content = reply
	} else {
		artifact = &domain.Artifact{
			ID:      string(artType) + "_001",
			Type:    artType,
			Title:   a.CurrentStage(),
			Status:  domain.Draft,
			Content: reply,
		}
	}

	if err := a.artifacts.Save(artifact); err != nil {
		a.report("⚠ Ошибка сохранения: " + err.Error())
		return
	}
	a.dirty = false
	a.report(fmt.Sprintf("✓ Артефакт %s сохранён", artifact.ID))
}

// slashCommand — разобранная chat-команда вида «/имя аргументы».
type slashCommand struct {
	name string // имя без «/» в нижнем регистре
	args string // остаток строки
}

// parseSlashCommand разбирает команду с префиксом «/»; ok=false, если
// ввод не начинается с «/» (например, путь «/usr/bin» тоже разбирается,
// но имя не совпадёт ни с одной командой и обработчик вернёт false).
func parseSlashCommand(input string) (slashCommand, bool) {
	s := strings.TrimSpace(input)
	if !strings.HasPrefix(s, "/") || len(s) == 1 {
		return slashCommand{}, false
	}
	name, args, _ := strings.Cut(s[1:], " ")
	return slashCommand{name: strings.ToLower(name), args: strings.TrimSpace(args)}, true
}

// runSlashCommand выполняет команды /approve, /build, /deploy, /fix,
// /validate, /theme, /clear и /help. Возвращает handled=false для
// неизвестных команд — тогда ввод уходит дальше как обычное сообщение.
func (a *App) runSlashCommand(input string) (bool, tea.Cmd) {
	cmd, ok := parseSlashCommand(input)
	if !ok {
		return false, nil
	}

	switch cmd.name {
	case "approve":
		a.approveCurrentStage()
		return true, a.refreshBranchCmd()

	case "build":
		command := cmd.args
		if command == "" {
			command = defaultBuildCommand()
		}
		return true, a.startBuild(command)

	case "deploy":
		return true, a.startDeploy(cmd.args)

	// /fix [N|action_id] — выполнить действие из вердикта ИИ: без аргумента
	// берётся выбранная стрелками кнопка, иначе — номер (1-based), action_id
	// или подстрока label. Go формирует промпт-исправление и отправляет LLM.
	case "fix":
		idx, ok := a.resolveFixTarget(cmd.args)
		if !ok {
			a.chat.AddSystemMessage("⚠ /fix: действие не найдено. Доступны: " +
				suggestedActionsHint(a.suggestedActions))
			return true, nil
		}
		return true, a.runSuggestedAction(idx)

	// /validate — асинхронная ИИ-валидация текущего этапа без утверждения:
	// вердикт становится блоком валидации и обновляет флаг canApprove.
	case "validate":
		return true, a.validateCurrentStage()

	case "theme":
		if cmd.args == "" {
			a.setTheme(NextTheme(CurrentTheme()))
			return true, nil
		}
		t, err := ParseTheme(cmd.args)
		if err != nil {
			a.chat.AddSystemMessage("⚠ " + err.Error())
			return true, nil
		}
		a.setTheme(t)
		return true, nil

	case "retry", "повторить":
		return true, a.retryLast()

	case "cache-stats":
		a.chat.AddSystemMessage(a.cacheStatsText())
		return true, nil

	case "clear-cache":
		a.chat.AddSystemMessage(a.clearCacheText())
		return true, nil

	case "clear":
		if !a.chat.Clear() {
			a.chat.AddSystemMessage("⚠ Нельзя очистить чат во время ответа AI")
			return true, nil
		}
		a.dirty = false
		a.notice = "чат очищен"
		return true, nil

	case "help":
		a.openHelp()
		return true, nil
	}
	return false, nil
}

// cacheStatsText — ответ на /cache-stats.
func (a *App) cacheStatsText() string {
	cache := llm.CacheOf(a.chat.client)
	if cache == nil {
		return "Кэш LLM не подключён"
	}
	return cache.Stats().String()
}

// clearCacheText выполняет /clear-cache и возвращает сообщение для чата.
func (a *App) clearCacheText() string {
	cache := llm.CacheOf(a.chat.client)
	if cache == nil {
		return "Кэш LLM не подключён"
	}
	n, err := cache.Clear()
	if err != nil {
		return fmt.Sprintf("⚠ Кэш очищен не полностью (удалено записей: %d): %v", n, err)
	}
	return fmt.Sprintf("Кэш LLM очищен (удалено записей: %d)", n)
}

// syncCache удаляет записи кэша, устаревшие из-за изменения артефактов.
func (a *App) syncCache() {
	if _, _, err := a.cacheSync.Sync(); err != nil {
		a.notice = "кэш: " + err.Error()
	}
}
