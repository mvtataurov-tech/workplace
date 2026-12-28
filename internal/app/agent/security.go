// AGENT-SEC-01/02: классификация риска операций и политика безопасности агента.
//
// Каждый вызов инструмента классифицируется по уровню риска (safe → critical).
// SecurityPolicy задаёт порог автоподтверждения, whitelist/blacklist shell-команд,
// заблокированные пути и лимиты. Политика загружается из секции agent.security
// файла .workplace/config.yaml.
package agent

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// --- AGENT-SEC-01: классификация риска операций ------------------------------

// OperationRisk — уровень риска операции инструмента.
type OperationRisk int

const (
	// RiskSafe — только чтение: file_read, git status/log/diff, think и т.п.
	RiskSafe OperationRisk = iota
	// RiskModerate — обратимая запись: file_write, git commit.
	RiskModerate
	// RiskHigh — выполнение команд и необратимые операции: shell_exec, git push,
	// удаление файлов.
	RiskHigh
	// RiskCritical — разрушительные операции: rm -rf /, git push --force, mcp_call.
	RiskCritical
)

// String возвращает человекочитаемое имя уровня риска (для YAML и логов).
func (r OperationRisk) String() string {
	switch r {
	case RiskSafe:
		return "safe"
	case RiskModerate:
		return "moderate"
	case RiskHigh:
		return "high"
	case RiskCritical:
		return "critical"
	default:
		return fmt.Sprintf("risk(%d)", int(r))
	}
}

// MarshalJSON сериализует риск строкой (аудит-лог читается человеком).
func (r OperationRisk) MarshalJSON() ([]byte, error) {
	b := make([]byte, 0, len(r.String())+2)
	b = append(b, '"')
	b = append(b, r.String()...)
	b = append(b, '"')
	return b, nil
}

// UnmarshalJSON разбирает риск из JSON (чтение аудит-лога) — симметрично
// MarshalJSON.
func (r *OperationRisk) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return fmt.Errorf("agent: неизвестный уровень риска операции: %w", err)
	}
	parsed, err := ParseOperationRisk(s)
	if err != nil {
		return err
	}
	*r = parsed
	return nil
}

// ParseOperationRisk разбирает строковое имя уровня риска (регистронезависимо).
func ParseOperationRisk(s string) (OperationRisk, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "safe":
		return RiskSafe, nil
	case "moderate":
		return RiskModerate, nil
	case "high":
		return RiskHigh, nil
	case "critical":
		return RiskCritical, nil
	default:
		return 0, fmt.Errorf("agent: неизвестный уровень риска %q (ожидался safe|moderate|high|critical)", s)
	}
}

// UnmarshalYAML позволяет задавать auto_approve_risk строкой в config.yaml.
func (r *OperationRisk) UnmarshalYAML(node *yaml.Node) error {
	var s string
	if err := node.Decode(&s); err != nil {
		return fmt.Errorf("agent: auto_approve_risk: ожидалась строка: %w", err)
	}
	parsed, err := ParseOperationRisk(s)
	if err != nil {
		return fmt.Errorf("agent: auto_approve_risk: %w", err)
	}
	*r = parsed
	return nil
}

// MarshalYAML сериализует риск строкой.
func (r OperationRisk) MarshalYAML() (any, error) { return r.String(), nil }

// defaultToolRisks — базовая классификация встроенных инструментов. Неизвестный
// инструмент считается RiskHigh (консервативное поведение: спросить пользователя).
var defaultToolRisks = map[string]OperationRisk{
	// Чтение и служебные операции.
	"file_read":           RiskSafe,
	"file_list":           RiskSafe,
	"file_search":         RiskSafe,
	"git_status":          RiskSafe,
	"git_log":             RiskSafe,
	"git_diff":            RiskSafe,
	"think":               RiskSafe,
	"context_get":         RiskSafe,
	"artifact_read":       RiskSafe,
	"task_tree":           RiskSafe,
	"ask_user":            RiskSafe,
	AttemptCompletionTool: RiskSafe,
	// Память агента (AGENT-MEM-03): чтение — safe.
	"memory_search": RiskSafe,
	"memory_list":   RiskSafe,
	"memory_recall": RiskSafe,
	// Обратимая запись.
	"file_write":        RiskModerate,
	"artifact_write":    RiskModerate,
	"git_commit":        RiskModerate,
	"task_create_story": RiskModerate,
	"task_sync":         RiskModerate,
	// Память агента (AGENT-MEM-03): запись/удаление — обратимая.
	"memory_store":  RiskModerate,
	"memory_delete": RiskModerate,
	// Выполнение команд и необратимые операции.
	"shell_exec":  RiskHigh,
	"git_push":    RiskHigh,
	"file_delete": RiskHigh,
	// Внешние вызовы через MCP — произвольный код на стороне сервера.
	"mcp_call": RiskCritical,
}

// criticalCommandRes — паттерны shell-команд, повышающие риск до RiskCritical:
// rm -rf /, git push --force, curl|sh, dd of=/dev/*, mkfs /dev/*.
var criticalCommandRes = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\brm\s+(-\w*[rf]\w*\s+)+/(\s|$)`),
	regexp.MustCompile(`(?i)\bgit\s+push\b[^\n|;&]*(--force|-f)(\s|$)`),
	regexp.MustCompile(`(?i)\b(curl|wget)\b[^\n|;&]*\|\s*(ba|z|dash)?sh\b`),
	regexp.MustCompile(`(?i)\bdd\b[^\n|;&]*\bof=/dev/`),
	regexp.MustCompile(`(?i)\bmkfs(\.\w+)?\s+/dev/`),
}

// DefaultToolRisk возвращает базовый риск инструмента по имени; неизвестный
// инструмент — RiskHigh.
func DefaultToolRisk(toolName string) OperationRisk {
	if r, ok := defaultToolRisks[toolName]; ok {
		return r
	}
	return RiskHigh
}

// ClassifyOperation определяет риск конкретного вызова инструмента с учётом
// аргументов: для shell_exec опасные паттерны (rm -rf /, git push --force,
// curl|sh и т.п.) повышают базовый RiskHigh до RiskCritical.
func ClassifyOperation(toolName string, args map[string]any) OperationRisk {
	base := DefaultToolRisk(toolName)
	if toolName == "shell_exec" && base >= RiskHigh {
		cmd, _ := args["command"].(string)
		for _, re := range criticalCommandRes {
			if re.MatchString(cmd) {
				return RiskCritical
			}
		}
	}
	return base
}

// --- AGENT-SEC-02: политика безопасности --------------------------------------

// Значения SecurityPolicy по умолчанию.
const (
	DefaultMaxFileSize         int64 = 1 << 20    // 1 МБ — лимит записываемого файла
	DefaultMaxShellOutput      int   = 100 * 1024 // 100 КБ — лимит вывода shell
	DefaultMaxTokensPerSession int   = 100_000    // лимит токенов на сессию
	DefaultAuditLogPath              = ".workplace/logs/agent-audit.log"
)

// SecurityPolicy — политика безопасности агента (AGENT-SEC-02). Загружается
// из секции agent.security файла .workplace/config.yaml.
type SecurityPolicy struct {
	// AutoApproveRisk — операции с риском не выше этого уровня подтверждаются
	// автоматически; более рискованные требуют явного решения пользователя.
	// Нулевое значение означает «не задан» и заполняется RiskModerate
	// (явный safe в YAML неотличим от нулевого значения).
	AutoApproveRisk OperationRisk `yaml:"auto_approve_risk"`

	// AllowedCommands — whitelist regex для shell_exec. Если список непустой,
	// КАЖДЫЙ сегмент командной строки (до и после |, &&, ;) обязан совпасть
	// хотя бы с одним паттерном.
	AllowedCommands []string `yaml:"allowed_commands"`

	// BlockedCommands — blacklist regex; приоритет выше whitelist. Проверяется
	// совпадение с полной командой.
	BlockedCommands []string `yaml:"blocked_commands"`

	// BlockedPaths — пути (абсолютные или от корня проекта), которые нельзя
	// читать/писать файловыми инструментами.
	BlockedPaths []string `yaml:"blocked_paths"`

	// MaxFileSize — лимит размера записываемого файла, байт (0 → DefaultMaxFileSize).
	MaxFileSize int64 `yaml:"max_file_size"`
	// MaxShellOutput — лимит вывода shell-команды, байт (0 → DefaultMaxShellOutput).
	MaxShellOutput int `yaml:"max_shell_output"`
	// MaxIterations — лимит итераций ReAct-цикла; >0 перекрывает
	// AgentConfig.MaxIterations (0 — не задан, действует лимит конфигурации).
	MaxIterations int `yaml:"max_iterations"`
	// RequireCompletion — задача считается выполненной только после
	// attempt_completion.
	RequireCompletion bool `yaml:"require_completion"`

	// MaxTokensPerSession — лимит суммарных токенов сессии (0 → DefaultMaxTokensPerSession).
	MaxTokensPerSession int `yaml:"max_tokens_per_session"`
	// MaxCostUSD — лимит стоимости сессии в USD (0 → без ограничения по стоимости).
	MaxCostUSD float64 `yaml:"max_cost_usd"`

	// AuditLog — путь аудит-лога относительно корня проекта.
	AuditLog string `yaml:"audit_log"`

	// autoApproveSet — порог автоподтверждения задан явно через
	// WithAutoApproveRisk (нулевой уровень RiskSafe не заменяется
	// значением по умолчанию при нормализации).
	autoApproveSet bool
}

// WithAutoApproveRisk возвращает копию политики с явно заданным порогом
// автоподтверждения. В отличие от прямого присваивания AutoApproveRisk,
// уровень RiskSafe сохраняется при нормализации (withDefaults), а не
// заменяется на RiskModerate. Используется режимом проекта «Сталкер».
func (p SecurityPolicy) WithAutoApproveRisk(r OperationRisk) SecurityPolicy {
	p.AutoApproveRisk = r
	p.autoApproveSet = true
	return p
}

// DefaultSecurityPolicy возвращает политику со значениями по умолчанию:
// автоподтверждение до moderate, 1 МБ на файл, 100 КБ вывод shell,
// 100k токенов на сессию.
func DefaultSecurityPolicy() SecurityPolicy {
	return SecurityPolicy{
		AutoApproveRisk:     RiskModerate,
		MaxFileSize:         DefaultMaxFileSize,
		MaxShellOutput:      DefaultMaxShellOutput,
		MaxTokensPerSession: DefaultMaxTokensPerSession,
		AuditLog:            DefaultAuditLogPath,
	}
}

// withDefaults возвращает копию политики с заполненными значениями по умолчанию.
func (p SecurityPolicy) withDefaults() SecurityPolicy {
	out := p
	if !out.autoApproveSet && out.AutoApproveRisk <= RiskSafe {
		out.AutoApproveRisk = RiskModerate
	}
	if out.MaxFileSize <= 0 {
		out.MaxFileSize = DefaultMaxFileSize
	}
	if out.MaxShellOutput <= 0 {
		out.MaxShellOutput = DefaultMaxShellOutput
	}
	if out.MaxTokensPerSession <= 0 {
		out.MaxTokensPerSession = DefaultMaxTokensPerSession
	}
	if strings.TrimSpace(out.AuditLog) == "" {
		out.AuditLog = DefaultAuditLogPath
	}
	return out
}

// Compile валидирует все regex-паттерны политики (вызывается до первого
// CheckCommand, чтобы невалидный паттерн был виден при загрузке конфигурации).
func (p *SecurityPolicy) Compile() error {
	for _, pat := range p.AllowedCommands {
		if _, err := regexp.Compile(pat); err != nil {
			return fmt.Errorf("agent: allowed_commands %q: %w", pat, err)
		}
	}
	for _, pat := range p.BlockedCommands {
		if _, err := regexp.Compile(pat); err != nil {
			return fmt.Errorf("agent: blocked_commands %q: %w", pat, err)
		}
	}
	return nil
}

// splitShellSegments разбивает командную строку на сегменты по разделителям
// shell (|, &, ;, перевод строки) и подстановкам (`$, () <>): каждый сегмент
// проверяется независимо, иначе инъекция вида «ls; rm -rf /» обходила бы
// whitelist по первому слову.
func splitShellSegments(command string) []string {
	return strings.FieldsFunc(command, func(r rune) bool {
		return strings.ContainsRune("|;&\n\r`$()<>", r)
	})
}

// CheckCommand проверяет shell-команду по политике (AGENT-SEC-04):
//  1. BlockedCommands — blacklist, приоритет выше whitelist: совпадение с полной
//     командой → *BlockedCommandError.
//  2. AllowedCommands — если список непустой, каждый непустой сегмент команды
//     обязан совпасть хотя бы с одним паттерном → иначе *CommandNotAllowedError.
func (p *SecurityPolicy) CheckCommand(command string) error {
	for _, pat := range p.BlockedCommands {
		re, err := regexp.Compile(pat)
		if err != nil {
			return fmt.Errorf("agent: blocked_commands %q: %w", pat, err)
		}
		if re.MatchString(command) {
			return &BlockedCommandError{Pattern: pat, Command: command}
		}
	}

	if len(p.AllowedCommands) == 0 {
		return nil // whitelist не задан — разрешены все (кроме blacklist)
	}
	for _, seg := range splitShellSegments(command) {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			continue // пустой сегмент (например, между «&&») — проверять нечего
		}
		ok := false
		for _, pat := range p.AllowedCommands {
			re, err := regexp.Compile(pat)
			if err != nil {
				return fmt.Errorf("agent: allowed_commands %q: %w", pat, err)
			}
			if re.MatchString(seg) {
				ok = true
				break
			}
		}
		if !ok {
			return &CommandNotAllowedError{Command: command, Segment: seg}
		}
	}
	return nil
}

// BlockedPathMatch проверяет, попадает ли абсолютный resolved-путь под один из
// blocked_paths. Паттерны без ведущего «/» разрешаются от корня проекта (root).
// Возвращает сработавший паттерн.
func (p *SecurityPolicy) BlockedPathMatch(root, resolved string) (string, bool) {
	for _, pat := range p.BlockedPaths {
		pat = strings.TrimSpace(pat)
		if pat == "" {
			continue
		}
		var abs string
		if filepath.IsAbs(pat) {
			abs = filepath.Clean(pat)
		} else {
			abs = filepath.Join(root, filepath.FromSlash(pat))
		}
		rel, err := filepath.Rel(abs, resolved)
		if err != nil {
			continue
		}
		if rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
			return pat, true
		}
	}
	return "", false
}

// CheckFileSize проверяет размер записываемых данных по MaxFileSize.
func (p *SecurityPolicy) CheckFileSize(size int64) error {
	limit := p.MaxFileSize
	if limit <= 0 {
		limit = DefaultMaxFileSize
	}
	if size > limit {
		return &FileTooLargeError{Size: size, Limit: limit}
	}
	return nil
}

// --- Загрузка политики из config.yaml -----------------------------------------

// securityFileYAML — секция agent.security в config.yaml проекта.
type securityFileYAML struct {
	Agent struct {
		Security SecurityPolicy `yaml:"security"`
	} `yaml:"agent"`
}

// LoadSecurityPolicy загружает политику безопасности из YAML-файла (секция
// agent.security), применяет значения по умолчанию и валидирует regex.
func LoadSecurityPolicy(path string) (*SecurityPolicy, error) {
	data, err := readFileForConfig(path)
	if err != nil {
		return nil, fmt.Errorf("agent: чтение политики безопасности %s: %w", path, err)
	}
	var f securityFileYAML
	if err := yaml.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("agent: разбор конфигурации %s: %w", path, err)
	}
	pol := f.Agent.Security.withDefaults()
	if err := pol.Compile(); err != nil {
		return nil, err
	}
	return &pol, nil
}
