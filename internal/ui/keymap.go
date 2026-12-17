package ui

import (
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

// Action — идентификатор действия, которому назначается горячая клавиша.
// Совпадает с ключом в секции keybindings конфига.
type Action string

// Действия, доступные для настройки.
const (
	ActionSave        Action = "save"         // сохранить текущий артефакт
	ActionApprove     Action = "approve"      // утвердить текущий этап
	ActionTaskTracker Action = "task_tracker" // открыть/закрыть таск-трекер
	ActionClearChat   Action = "clear_chat"   // очистить чат
	ActionRebuild     Action = "rebuild"      // перезапустить сборку
	ActionTheme       Action = "theme"        // переключить тему
	ActionHelp        Action = "help"         // показать справку
	ActionClose       Action = "close"        // закрыть модальное окно / выйти
)

// Keymap — раскладка горячих клавиш. Значения — строки клавиш в формате
// bubbletea (tea.KeyMsg.String()): «ctrl+s», «esc», «?».
type Keymap struct {
	Save        string
	Approve     string
	TaskTracker string
	ClearChat   string
	Rebuild     string
	Theme       string
	Help        string
	Close       string
}

// Binding — одна запись раскладки для справки.
type Binding struct {
	Action      Action
	Key         string
	Description string
}

// DefaultKeymap возвращает раскладку по умолчанию.
func DefaultKeymap() Keymap {
	return Keymap{
		Save:        "ctrl+s",
		Approve:     "ctrl+enter",
		TaskTracker: "ctrl+b",
		ClearChat:   "ctrl+l",
		Rebuild:     "ctrl+r",
		Theme:       "ctrl+t",
		Help:        "?",
		Close:       "esc",
	}
}

// actions — все действия в порядке показа в справке.
var actions = []Action{
	ActionSave, ActionApprove, ActionTaskTracker, ActionClearChat,
	ActionRebuild, ActionTheme, ActionHelp, ActionClose,
}

// actionDescriptions — описания действий для справки.
var actionDescriptions = map[Action]string{
	ActionSave:        "Сохранить текущий артефакт (последний ответ AI)",
	ActionApprove:     "Утвердить текущий этап",
	ActionTaskTracker: "Открыть таск-трекер / вернуться к этапам",
	ActionClearChat:   "Очистить чат",
	ActionRebuild:     "Перезапустить сборку",
	ActionTheme:       "Переключить тему (dark → light → high-contrast)",
	ActionHelp:        "Показать справку",
	ActionClose:       "Закрыть окно / отменить / выйти",
}

// Description возвращает описание действия.
func (a Action) Description() string { return actionDescriptions[a] }

// Key возвращает клавишу действия.
func (k Keymap) Key(a Action) string {
	switch a {
	case ActionSave:
		return k.Save
	case ActionApprove:
		return k.Approve
	case ActionTaskTracker:
		return k.TaskTracker
	case ActionClearChat:
		return k.ClearChat
	case ActionRebuild:
		return k.Rebuild
	case ActionTheme:
		return k.Theme
	case ActionHelp:
		return k.Help
	case ActionClose:
		return k.Close
	}
	return ""
}

// set назначает клавишу действию.
func (k *Keymap) set(a Action, key string) {
	switch a {
	case ActionSave:
		k.Save = key
	case ActionApprove:
		k.Approve = key
	case ActionTaskTracker:
		k.TaskTracker = key
	case ActionClearChat:
		k.ClearChat = key
	case ActionRebuild:
		k.Rebuild = key
	case ActionTheme:
		k.Theme = key
	case ActionHelp:
		k.Help = key
	case ActionClose:
		k.Close = key
	}
}

// Bindings возвращает все привязки в порядке показа в справке.
func (k Keymap) Bindings() []Binding {
	out := make([]Binding, 0, len(actions))
	for _, a := range actions {
		out = append(out, Binding{Action: a, Key: k.Key(a), Description: a.Description()})
	}
	return out
}

// Matches сообщает, соответствует ли нажатая клавиша (tea.KeyMsg.String())
// действию. Для «ctrl+enter» принимается и «ctrl+j»: большинство терминалов
// не отличают Ctrl+Enter от Enter и передают его как перевод строки.
func (k Keymap) Matches(a Action, pressed string) bool {
	bound := k.Key(a)
	if bound == "" {
		return false
	}
	if pressed == bound {
		return true
	}
	return bound == "ctrl+enter" && pressed == "ctrl+j"
}

// ActionFor возвращает действие, назначенное нажатой клавише.
func (k Keymap) ActionFor(pressed string) (Action, bool) {
	for _, a := range actions {
		if k.Matches(a, pressed) {
			return a, true
		}
	}
	return "", false
}

// reservedKeys — клавиши, которые нельзя переназначать: они заняты
// выходом, навигацией и вводом текста.
var reservedKeys = map[string]bool{
	"ctrl+c": true, "tab": true, "enter": true, "backspace": true,
	"up": true, "down": true, "left": true, "right": true, "space": true,
}

// keyAliases — синонимы названий клавиш.
var keyAliases = map[string]string{
	"control": "ctrl", "return": "enter", "escape": "esc", "del": "delete",
}

// NormalizeKey приводит запись клавиши к формату bubbletea:
// нижний регистр, без пробелов вокруг «+», «Control+S» → «ctrl+s».
func NormalizeKey(s string) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) == 1 {
		return s // «?», «Q» и т.п. — один символ как есть
	}
	parts := strings.Split(strings.ToLower(s), "+")
	for i, p := range parts {
		p = strings.TrimSpace(p)
		if alias, ok := keyAliases[p]; ok {
			p = alias
		}
		parts[i] = p
	}
	return strings.Join(parts, "+")
}

// Validate проверяет раскладку: клавиши не пустые, не зарезервированы,
// не повторяются, а одиночные печатаемые символы разрешены только для
// справки (иначе они мешали бы вводу текста в чате).
func (k Keymap) Validate() error {
	var problems []string
	used := make(map[string]Action)

	for _, a := range actions {
		key := k.Key(a)
		switch {
		case key == "":
			problems = append(problems, fmt.Sprintf("%s: пустая клавиша", a))
			continue
		case reservedKeys[key]:
			problems = append(problems, fmt.Sprintf("%s: клавиша %q зарезервирована", a, key))
		case utf8.RuneCountInString(key) == 1 && a != ActionHelp:
			problems = append(problems, fmt.Sprintf("%s: одиночный символ %q мешает вводу в чате (используйте ctrl+…)", a, key))
		}
		if prev, dup := used[key]; dup {
			problems = append(problems, fmt.Sprintf("%s: клавиша %q уже назначена на %s", a, key, prev))
		}
		used[key] = a
	}
	// ctrl+enter и ctrl+j — одна и та же клавиша для большинства терминалов.
	if (used["ctrl+enter"] != "" && used["ctrl+j"] != "") && used["ctrl+enter"] != used["ctrl+j"] {
		problems = append(problems, "ctrl+enter и ctrl+j неразличимы в терминале")
	}

	if len(problems) > 0 {
		sort.Strings(problems)
		return fmt.Errorf("ui: некорректные горячие клавиши: %s", strings.Join(problems, "; "))
	}
	return nil
}

// WithOverrides возвращает раскладку с переопределёнными действиями.
// Неизвестные имена действий — ошибка. Клавиши нормализуются.
func (k Keymap) WithOverrides(overrides map[string]string) (Keymap, error) {
	known := make(map[Action]bool, len(actions))
	for _, a := range actions {
		known[a] = true
	}

	var unknown []string
	for name, key := range overrides {
		a := Action(strings.ToLower(strings.TrimSpace(name)))
		if !known[a] {
			unknown = append(unknown, name)
			continue
		}
		k.set(a, NormalizeKey(key))
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return DefaultKeymap(), fmt.Errorf("ui: неизвестные действия в keybindings: %s", strings.Join(unknown, ", "))
	}
	if err := k.Validate(); err != nil {
		return DefaultKeymap(), err
	}
	return k, nil
}

// LoadKeymap читает раскладку из конфига (обычно .workplace/config.yaml).
// Отсутствующий файл, ошибки разбора и некорректные клавиши не фатальны:
// возвращается раскладка по умолчанию (подробности — через LoadConfig).
func LoadKeymap(path string) Keymap {
	cfg, _ := LoadConfig(path)
	return cfg.Keymap
}
