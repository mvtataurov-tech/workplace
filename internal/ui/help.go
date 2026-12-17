package ui

import "strings"

// helpText — справка по управлению и командам чата.
// Показывается по клавише «h» (на сайдбаре) или командам help / ? / справка.
func helpText() string {
	lines := []string{
		"── Управление ──",
		"Tab — фокус сайдбар/панель · ↑↓ (k/j) — выбор этапа",
		"b — запуск сборки · c — закрыть панель сборки",
		"h / ? — эта справка",
		"Esc во время сборки — отмена команды",
		"Esc / q / Ctrl+C — выход из приложения",
		"",
		"── Команды чата ──",
		"утверждаю — утвердить текущий этап (git-коммит «Approve <stage>»)",
		"build [команда] — запуск сборки (по умолчанию go build ./...)",
		"ci — диалог генерации GitHub Actions workflow",
		"ci [имя:] cmd ; [имя:] cmd — генерация ci.yml с шагами + git-коммит",
		"help / ? / справка — эта справка",
	}
	return strings.Join(lines, "\n")
}

// isHelpCommand проверяет, является ли ввод командой справки:
// «help», «:help», «?» или «справка» (регистронезависимо).
func isHelpCommand(input string) bool {
	switch strings.ToLower(strings.TrimSpace(input)) {
	case "help", ":help", "?", "справка":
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
