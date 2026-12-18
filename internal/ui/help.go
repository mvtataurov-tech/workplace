package ui

import "strings"

// helpText — справка по управлению и командам чата для раскладки по умолчанию.
func helpText() string { return helpTextFor(DefaultKeymap()) }

// helpTextFor — справка по управлению и командам чата с учётом раскладки.
// Показывается по клавише «h» (на сайдбаре) или командам help / справка.
func helpTextFor(km Keymap) string {
	lines := []string{
		"── Управление ──",
		"Tab — фокус сайдбар/панель · ↑↓ (k/j) — выбор этапа",
		"t — дерево задач (←→ свернуть/развернуть, ↑↓ выбор, Enter — детали, r — sync, Esc/t — назад)",
		"b — запуск сборки · c — закрыть панель сборки",
		"h — эта справка",
		"Esc во время сборки — отмена команды",
		"Esc / q — выход из приложения · Ctrl+C — отмена стриминга ответа, вне стриминга — выход",
		"",
		"── Горячие клавиши ──",
	}
	for _, b := range km.Bindings() {
		lines = append(lines, b.Key+" — "+b.Description)
	}
	lines = append(lines,
		"",
		"── Команды чата ──",
		"/approve (утверждаю) — утвердить текущий этап (git-коммит «Approve <stage>»)",
		"/build [команда] (build) — запуск сборки (по умолчанию go build ./...)",
		"/deploy [команда] — запуск деплоя (команда или WORKPLACE_DEPLOY_CMD)",
		"/theme [dark|light|high-contrast] — тема (без аргумента — следующая)",
		"/retry (повторить) — повторить отменённый или прерванный ответ AI",
		"/cache-stats — статистика кэша LLM · /clear-cache — очистить кэш ответов",
		"/clear — очистить чат · /help (help, ?, справка) — эта справка",
		"ci — диалог генерации GitHub Actions workflow",
		"ci [имя:] cmd ; [имя:] cmd — генерация ci.yml с шагами + git-коммит",
		"feature <id> <название> — новая фича; story <id> <feature_id> <название> — история + ветка",
		"status <story_id> <draft|in_progress|done> · sync — статусы по PR",
		"mcp tools · mcp call <инструмент> [JSON] — инструменты MCP-шлюза",
	)
	return strings.Join(lines, "\n")
}

// isHelpCommand проверяет, является ли ввод командой справки:
// «help», «:help», «?» или «справка» (регистронезависимо).
func isHelpCommand(input string) bool {
	switch strings.ToLower(strings.TrimSpace(input)) {
	case "help", ":help", "/help", "?", "справка":
		return true
	}
	return false
}

// parseCICommand разбирает chat-команду генерации CI/CD:
//
//	"ci" / ":ci"        → ("", true)  — запуск диалога шагов;
//	"ci <шаги>"         → (<шаги>, true) — немедленная генерация.
func parseCICommand(input string) (string, bool) {
	s := strings.TrimSpace(input)
	lower := strings.ToLower(s)

	for _, prefix := range []string{"ci ", ":ci "} {
		if strings.HasPrefix(lower, prefix) {
			return strings.TrimSpace(s[len(prefix):]), true
		}
	}

	switch lower {
	case "ci", ":ci":
		return "", true
	}
	return "", false
}

// stageDescriptions — краткое описание этапов жизненного цикла для справки.
var stageDescriptions = map[string]string{
	"Epic":           "Формулировка эпика: цель и границы функциональности.",
	"Requirements":   "Функциональные и нефункциональные требования к системе.",
	"Architecture":   "Архитектурные решения: компоненты, слои, технологии.",
	"Features":       "Разбиение эпика на функции продукта.",
	"Stories":        "Пользовательские истории с критериями приёмки.",
	"Implementation": "Генерация кода по историям и коммиты в feature-ветки.",
	"Build":          "Сборка, тесты и CI/CD: запуск команд и генерация workflow.",
}

// StageDescription возвращает описание этапа по его названию в сайдбаре.
func StageDescription(stage string) string {
	if d, ok := stageDescriptions[stage]; ok {
		return d
	}
	return "Описание этапа недоступно."
}

// chatCommandHelp — команды чата для справки: команда и описание.
var chatCommandHelp = [][2]string{
	{"/approve", "Утвердить текущий этап (то же, что «утверждаю»)"},
	{"/build [команда]", "Запустить сборку (по умолчанию go build ./...)"},
	{"/deploy [команда]", "Запустить деплой (команда или WORKPLACE_DEPLOY_CMD)"},
	{"/theme [имя]", "Сменить тему: dark, light, high-contrast"},
	{"/cache-stats", "Статистика кэша LLM: попадания, промахи, сэкономленные токены"},
	{"/clear-cache", "Очистить кэш ответов LLM"},
	{"/clear", "Очистить чат"},
	{"/help", "Показать эту справку"},
}

// HelpPanel — модальное окно справки: горячие клавиши, описание текущего
// этапа и команды чата.
type HelpPanel struct {
	keymap Keymap
	stage  string
	offset int // прокрутка по строкам
}

// NewHelpPanel создаёт панель справки для раскладки.
func NewHelpPanel(keymap Keymap) *HelpPanel {
	return &HelpPanel{keymap: keymap}
}

// SetStage задаёт текущий этап (для секции «Текущий этап»).
func (h *HelpPanel) SetStage(stage string) { h.stage = stage }

// SetKeymap обновляет раскладку.
func (h *HelpPanel) SetKeymap(km Keymap) { h.keymap = km }

// Scroll сдвигает прокрутку на delta строк (не уходя выше начала).
func (h *HelpPanel) Scroll(delta int) {
	h.offset += delta
	if h.offset < 0 {
		h.offset = 0
	}
}

// Reset сбрасывает прокрутку (при открытии).
func (h *HelpPanel) Reset() { h.offset = 0 }

// Render возвращает полный текст справки без рамки.
func (h *HelpPanel) Render() string {
	var b strings.Builder

	width := 0
	for _, bd := range h.keymap.Bindings() {
		if n := len([]rune(bd.Key)); n > width {
			width = n
		}
	}
	for _, c := range chatCommandHelp {
		if n := len([]rune(c[0])); n > width {
			width = n
		}
	}
	pad := func(s string) string {
		if n := width - len([]rune(s)); n > 0 {
			return s + strings.Repeat(" ", n)
		}
		return s
	}

	b.WriteString(modalTitleStyle.Render("Горячие клавиши") + "\n")
	for _, bd := range h.keymap.Bindings() {
		b.WriteString("  " + modalKeyStyle.Render(pad(bd.Key)) + "  " + bd.Description + "\n")
	}

	if h.stage != "" {
		b.WriteString("\n" + modalTitleStyle.Render("Текущий этап: "+h.stage) + "\n")
		b.WriteString("  " + StageDescription(h.stage) + "\n")
	}

	b.WriteString("\n" + modalTitleStyle.Render("Команды чата") + "\n")
	for _, c := range chatCommandHelp {
		b.WriteString("  " + modalKeyStyle.Render(pad(c[0])) + "  " + c[1] + "\n")
	}

	b.WriteString("\n" + hintStyle.Render("↑↓ — прокрутка · "+h.keymap.Help+" / "+h.keymap.Close+" — закрыть"))
	return b.String()
}

// View возвращает модальное окно с прокруткой, вписанное в размеры терминала.
func (h *HelpPanel) View(width, height int) string {
	lines := strings.Split(h.Render(), "\n")

	// Рамка и отступы забирают 2 строки сверху/снизу и 6 столбцов.
	visible := height - 4
	if visible < 5 {
		visible = 5
	}
	if len(lines) > visible {
		maxOffset := len(lines) - visible
		if h.offset > maxOffset {
			h.offset = maxOffset
		}
		lines = lines[h.offset : h.offset+visible]
	}

	box := modalStyle
	if width > 0 {
		inner := width - 8
		if inner > 90 {
			inner = 90
		}
		if inner >= 20 {
			box = box.Width(inner)
		}
	}
	return box.Render(strings.Join(lines, "\n"))
}
