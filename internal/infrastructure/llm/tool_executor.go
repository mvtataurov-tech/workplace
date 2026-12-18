package llm

import (
	"errors"
	"fmt"
	"go/parser"
	"go/scanner"
	"go/token"
	"strings"
	"sync"
)

// ToolFunc — реализация инструмента: аргументы (распарсенные из JSON)
// → результат выполнения строкой. Ошибка возвращается как Go-ошибка;
// в QwenValidator она превращается в сообщение «Ошибка инструмента» для LLM.
type ToolFunc func(args map[string]interface{}) (string, error)

// ToolRegistry — реестр инструментов Function Calling: описания для промпта
// и запроса + реализации. Потокобезопасен (валидатор может работать из
// разных горутины TUI/веб).
type ToolRegistry struct {
	mu    sync.RWMutex
	order []string                    // имена в порядке регистрации (детерминизм)
	funcs map[string]registeredTool
}

type registeredTool struct {
	tool Tool
	fn   ToolFunc
}

// NewToolRegistry создаёт реестр с базовым набором инструментов валидатора.
func NewToolRegistry() *ToolRegistry {
	r := &ToolRegistry{funcs: make(map[string]registeredTool)}
	r.Register(CheckGoSyntaxTool.Name, CheckGoSyntaxTool.Description,
		CheckGoSyntaxTool.Parameters, checkGoSyntax)
	return r
}

// Register добавляет (или заменяет) инструмент. Описания отдаются LLM
// в порядке регистрации.
func (r *ToolRegistry) Register(name, description string, parameters map[string]interface{}, fn ToolFunc) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, dup := r.funcs[name]; !dup {
		r.order = append(r.order, name)
	}
	r.funcs[name] = registeredTool{
		tool: Tool{Name: name, Description: description, Parameters: parameters},
		fn:   fn,
	}
}

// Tools — описания инструментов для запроса к LLM (в порядке регистрации).
func (r *ToolRegistry) Tools() []Tool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Tool, 0, len(r.order))
	for _, name := range r.order {
		out = append(out, r.funcs[name].tool)
	}
	return out
}

// Names — имена зарегистрированных инструментов.
func (r *ToolRegistry) Names() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return append([]string(nil), r.order...)
}

// Execute выполняет инструмент по имени. Неизвестное имя — ошибка
// «unknown tool» со списком доступных: QwenValidator возвращает её модели
// как результат, и модель может скорректироваться.
func (r *ToolRegistry) Execute(name string, args map[string]interface{}) (string, error) {
	r.mu.RLock()
	rt, ok := r.funcs[name]
	var names []string
	for _, n := range r.order {
		names = append(names, fmt.Sprintf("%q", n))
	}
	r.mu.RUnlock()

	if !ok {
		return "", fmt.Errorf("unknown tool %q: доступны: %s", name, strings.Join(names, ", "))
	}
	return rt.fn(args)
}

// --- Инструмент check_go_syntax ---------------------------------------------------

// CheckGoSyntaxTool — описание инструмента для LLM (JSON Schema параметров).
var CheckGoSyntaxTool = Tool{
	Name:        "check_go_syntax",
	Description: "Проверяет синтаксис Go-кода: парсит файл через go/parser и возвращает \"Valid\" или ошибку парсера с номером строки.",
	Parameters: map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"file_content": map[string]interface{}{
				"type":        "string",
				"description": "Содержимое Go-файла для проверки синтаксиса",
			},
		},
		"required": []string{"file_content"},
	},
}

// checkGoSyntax — реализация: go/parser.ParseFile с go/token.NewFileSet.
// Синтаксическая ошибка — это УСПЕШНЫЙ результат инструмента (строка для LLM),
// а не Go-ошибка: ошибка Go-типа означает только сбой самого инструмента
// (например, отсутствующий аргумент).
func checkGoSyntax(args map[string]interface{}) (string, error) {
	content, err := stringArg(args, "file_content")
	if err != nil {
		return "", err
	}

	fset := token.NewFileSet()
	_, perr := parser.ParseFile(fset, "input.go", content, parser.AllErrors)
	if perr == nil {
		return "Valid", nil
	}

	// С списком ошибок парсера (parser.AllErrors) берём первую — с позицией.
	var list scanner.ErrorList
	if errors.As(perr, &list) && len(list) > 0 {
		e := list[0]
		return fmt.Sprintf("Ошибка на строке %d: %s", e.Pos.Line, e.Msg), nil
	}
	return fmt.Sprintf("Ошибка парсера: %v", perr), nil
}

// stringArg — обязательный строковый аргумент инструмента.
func stringArg(args map[string]interface{}, name string) (string, error) {
	v, ok := args[name]
	if !ok || v == nil {
		return "", fmt.Errorf("аргумент %q обязателен", name)
	}
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("аргумент %q: ожидается строка, получен %T", name, v)
	}
	return s, nil
}
