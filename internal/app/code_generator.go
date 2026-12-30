package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// codeLLM — необходимый CodeGenerator метод LLM-клиента.
// llm.LLMClient его удовлетворяет структурно.
type codeLLM interface {
	Chat(ctx context.Context, messages []llm.Message, opts llm.ChatOptions) (*llm.Response, error)
}

// GeneratedFile — файл, извлечённый из ответа LLM.
type GeneratedFile struct {
	Filename string // имя файла (из директивы «// filename: X» / «# filename: X» или сгенерированное)
	Content  string // содержимое файла
}

// codeValidator проверяет сгенерированные файлы линтерами языка.
type codeValidator interface {
	Validate(ctx context.Context, lang domain.Language, dir string, files []string) ValidationReport
}

// CodeGenerator генерирует код по истории: собирает контекст через
// ContextBuilder, запрашивает LLM с промптом выбранного языка, парсит
// code blocks из ответа, записывает файлы, запускает форматтеры и линтеры
// и делает git-коммит.
//
// Двухэтапный режим (см. code_staging.go): GenerateAndStage пишет файлы
// в staging-зону (.workplace/staging/) без коммита — пользователь проверяет
// и правит их в панели Review (Monaco), а CommitPending применяет
// утверждённые файлы в проект и коммитит. GenerateCode — классический
// одноэтапный путь: сгенерировать и сразу закоммитить.
type CodeGenerator struct {
	builder   *ContextBuilder
	llm       codeLLM
	git       gitCommitter
	config    ProjectConfig
	validator codeValidator
	report    ValidationReport   // отчёт последней проверки
	outputDir string             // директория для записи сгенерированных файлов
	model     string             // модель LLM (пусто — из конфигурации клиента)
	cacheSync *ArtifactCacheSync // инвалидация кэша LLM при изменении артефактов

	stagingDir string // staging-директория GenerateAndStage (пусто — outputDir/.workplace/staging)
	pendingMu  sync.Mutex
	pending    *PendingSet // pending-набор последней генерации (nil — пуст)
}

// NewCodeGenerator создаёт генератор кода. store используется
// и как хранилище артефактов, и как источник контекста. Необязательный
// config задаёт язык, фреймворк и тестовый фреймворк (по умолчанию — Go).
func NewCodeGenerator(llmClient codeLLM, store contextSource, g gitCommitter, config ...ProjectConfig) *CodeGenerator {
	var cfg ProjectConfig
	if len(config) > 0 {
		cfg = config[0]
	}
	cfg = cfg.normalized()

	builder := NewContextBuilder(store)
	builder.SetSourceExtensions(cfg.Language.Info().Extensions)

	return &CodeGenerator{
		builder:   builder,
		llm:       llmClient,
		git:       g,
		config:    cfg,
		validator: NewCodeValidator(nil),
		outputDir: ".",
	}
}

// Config возвращает действующую конфигурацию проекта.
func (g *CodeGenerator) Config() ProjectConfig { return g.config }

// SetOutputDir задаёт директорию для записи сгенерированных файлов.
func (g *CodeGenerator) SetOutputDir(dir string) {
	if dir != "" {
		g.outputDir = dir
	}
}

// SetStagingDir задаёт staging-директорию для GenerateAndStage (по
// умолчанию — DefaultStagingDir внутри outputDir). Относительный путь
// разрешается от текущего каталога процесса.
func (g *CodeGenerator) SetStagingDir(dir string) {
	if dir != "" {
		g.stagingDir = dir
	}
}

// SetSourceDir пробрасывает директорию исходного кода в ContextBuilder.
func (g *CodeGenerator) SetSourceDir(dir string) {
	g.builder.SetSourceDir(dir)
}

// SetMaxTokens задаёт лимит токенов контекста.
func (g *CodeGenerator) SetMaxTokens(n int) {
	g.builder.SetMaxTokens(n)
}

// SetExternal подключает внешний источник требований (см. ContextBuilder.SetExternal).
func (g *CodeGenerator) SetExternal(f ExternalFetcher, timeout time.Duration) {
	g.builder.SetExternal(f, timeout)
}

// ExternalWarnings — предупреждения о недоступных внешних источниках.
func (g *CodeGenerator) ExternalWarnings() []string { return g.builder.ExternalWarnings() }

// SetCacheSync подключает синхронизацию кэша LLM с артефактами: перед
// каждой генерацией устаревшие записи кэша удаляются.
func (g *CodeGenerator) SetCacheSync(s *ArtifactCacheSync) { g.cacheSync = s }

// SetModel задаёт модель LLM для генерации.
func (g *CodeGenerator) SetModel(model string) {
	g.model = model
}

// SetValidator подменяет валидатор кода (nil отключает проверку).
func (g *CodeGenerator) SetValidator(v codeValidator) {
	g.validator = v
}

// LastReport возвращает отчёт проверки кода после последней генерации.
func (g *CodeGenerator) LastReport() ValidationReport { return g.report }

// codeGenPrompt возвращает инструкцию генерации для языка проекта.
func (g *CodeGenerator) codeGenPrompt() string {
	return llm.CodePrompt(g.config.Language, llm.PromptOptions{
		Framework:     g.config.Framework,
		TestFramework: g.config.TestFramework,
	})
}

// GenerateCode генерирует код для истории storyID (одноэтапный путь):
// контекст → LLM → парсинг code blocks → запись файлов → форматтеры
// и линтеры языка → git-коммит.
//
// Замечания линтеров не прерывают генерацию (код уже написан и
// закоммичен): смотрите LastReport.
//
// Prompt injection: всё содержимое артефактов и файлов проекта приходит
// в промпт через BuildForStory — системный промпт содержит инструкцию
// изоляции данных (guardInstruction), а сами данные обёрнуты в
// <project_files>…</project_files>. Инструкция генерации (codeGenPrompt)
// — доверенная часть генератора, а не пользовательские данные, поэтому
// добавляется последним сообщением без обёртки. Ответ LLM защищён отдельно:
// parseCodeBlocksFor + safeJoin (path traversal, ErrPathTraversal).
func (g *CodeGenerator) GenerateCode(storyID string) error {
	g.report = ValidationReport{Language: g.config.Language}

	// 1–4. Контекст → LLM → code blocks.
	files, err := g.generateFiles(storyID)
	if err != nil {
		return err
	}

	// 5. Запись файлов в проект.
	paths, err := writeGeneratedFiles(g.outputDir, files)
	if err != nil {
		return err
	}

	// 6. Форматтеры и линтеры языка (форматтеры правят файлы до коммита).
	g.runValidation(g.outputDir, paths)

	// 7. Git-коммит сгенерированного кода.
	return g.commitGenerated(storyID, paths)
}

// generateFiles выполняет шаги 0–4 генерации: синхронизация кэша LLM,
// контекст истории (BuildForStory с guard-разделителями), запрос к LLM
// и парсинг code blocks из ответа. Общий ядро GenerateCode и
// GenerateAndStage.
func (g *CodeGenerator) generateFiles(storyID string) ([]GeneratedFile, error) {
	// 0. Кэш LLM актуален, только пока артефакты не менялись.
	if _, _, err := g.cacheSync.Sync(); err != nil {
		return nil, err
	}

	// 1. Контекст из артефактов проекта (guard-разделители и инструкция
	//    изоляции данных добавлены ContextBuilder).
	messages, err := g.builder.BuildForStory(storyID)
	if err != nil {
		return nil, err
	}

	// 2. Инструкция генерации для языка проекта — доверенная инструкция
	//    (не данные), последним сообщением.
	messages = append(messages, llm.Message{Role: "user", Content: g.codeGenPrompt()})

	// 3. Запрос к LLM.
	resp, err := g.llm.Chat(context.Background(), messages, llm.ChatOptions{
		Model:     g.model,
		CacheTags: []string{StageTag(domain.StageStories)},
	})
	if err != nil {
		return nil, fmt.Errorf("app: запрос кода к LLM: %w", err)
	}

	// 4. Парсинг code blocks из ответа.
	return parseCodeBlocksFor(resp.Content, g.config.Language)
}

// writeGeneratedFiles записывает файлы генерации в dir (safeJoin — защита
// от path traversal в именах файлов, присланных LLM) и возвращает их
// относительные пути в порядке ответа.
func writeGeneratedFiles(dir string, files []GeneratedFile) ([]string, error) {
	paths := make([]string, 0, len(files))
	for _, f := range files {
		path, err := safeJoin(dir, f.Filename)
		if err != nil {
			return nil, err
		}

		// Создаём поддиректории (например, utils/helper.go).
		if d := filepath.Dir(path); d != "." && d != "" {
			if err := os.MkdirAll(d, 0o755); err != nil {
				return nil, fmt.Errorf("app: создание директории %q: %w", d, err)
			}
		}

		if err := os.WriteFile(path, []byte(f.Content), 0o644); err != nil {
			return nil, fmt.Errorf("app: запись файла %q: %w", path, err)
		}
		paths = append(paths, f.Filename)
	}
	return paths, nil
}

// runValidation запускает форматтеры и линтеры языка для файлов в dir.
// Замечания не прерывают генерацию — отчёт доступен через LastReport.
func (g *CodeGenerator) runValidation(dir string, paths []string) {
	if g.validator != nil && !g.config.SkipValidation {
		g.report = g.validator.Validate(context.Background(), g.config.Language, dir, paths)
	}
}

// commitGenerated фиксирует сгенерированные файлы git-коммитом.
// Повторная генерация с тем же результатом (например, из кэша LLM) даёт
// «нечего коммитить» — файлы уже зафиксированы, это не ошибка.
func (g *CodeGenerator) commitGenerated(storyID string, paths []string) error {
	message := GeneratedCommitMessage(storyID)
	if err := g.git.Commit(message, paths); err != nil && !errors.Is(err, domain.ErrNothingToCommit) {
		return fmt.Errorf("app: git commit %q: %w", message, err)
	}
	return nil
}

// parseCodeBlocks извлекает файлы из ответа LLM для языка по умолчанию (Go).
func parseCodeBlocks(response string) ([]GeneratedFile, error) {
	return parseCodeBlocksFor(response, domain.DefaultLanguage)
}

// parseCodeBlocksFor извлекает файлы из fenced-блоков кода (```go,
// ```python, ```ts и т. д.). Имя файла блока берётся из комментария
// «// filename: X» или «# filename: X» в первых строках блока; если
// директивы нет — generated_N с расширением языка блока (или lang).
// Блоки с посторонним тегом (bash, json, text) без директивы filename
// пропускаются: это пояснения, а не файлы проекта.
func parseCodeBlocksFor(response string, lang domain.Language) ([]GeneratedFile, error) {
	var files []GeneratedFile

	inBlock := false
	index := 0
	tag := ""
	var current []string

	for _, line := range strings.Split(response, "\n") {
		trimmed := strings.TrimSpace(line)

		switch {
		case !inBlock && strings.HasPrefix(trimmed, "```"):
			// Начало блока кода; тег — всё после обратных кавычек.
			inBlock = true
			current = nil
			tag = strings.ToLower(strings.TrimSpace(strings.TrimLeft(trimmed, "`")))

		case inBlock && trimmed == "```":
			// Конец блока — сохраняем файл.
			inBlock = false
			index++
			f, hasName, err := toGeneratedFile(current, index, blockLanguage(tag, lang))
			if err != nil {
				continue
			}
			if !hasName && tag != "" {
				if _, known := domain.LanguageByFenceTag(tag); !known {
					continue // bash, json, text и т. п. без имени файла
				}
			}
			files = append(files, f)

		case inBlock:
			current = append(current, line)
		}
	}

	if len(files) == 0 {
		return nil, fmt.Errorf("app: в ответе LLM не найдено ни одного code block")
	}
	return files, nil
}

// blockLanguage выбирает язык блока: по тегу fence, иначе — язык проекта.
func blockLanguage(tag string, fallback domain.Language) domain.Language {
	if l, ok := domain.LanguageByFenceTag(tag); ok {
		return l
	}
	return fallback
}

// toGeneratedFile превращает строки блока в файл. Директива имени
// («// filename: X» или «# filename: X») ищется в первых трёх строках и
// удаляется из тела. hasName сообщает, найдена ли директива.
func toGeneratedFile(lines []string, index int, lang domain.Language) (f GeneratedFile, hasName bool, err error) {
	f = GeneratedFile{Filename: fmt.Sprintf("generated_%d%s", index, lang.Extension())}

	body := lines
	for i, line := range lines {
		if i >= 3 {
			break // директива ищется только в первых строках
		}
		if name, ok := extractFilenameDirective(line); ok {
			f.Filename = name
			hasName = true
			// Убираем строку с директивой из тела файла.
			body = append(append([]string{}, lines[:i]...), lines[i+1:]...)
			break
		}
	}

	content := strings.TrimSpace(strings.Join(body, "\n"))
	if content == "" {
		return f, hasName, fmt.Errorf("app: пустой code block #%d", index)
	}
	f.Content = content + "\n"

	return f, hasName, nil
}

// commentPrefixes — префиксы комментариев, в которых допустима директива.
var commentPrefixes = []string{"//", "#", "/*", "<!--", "--"}

// extractFilenameDirective ищет в строке директиву «// filename: X»
// (также «# filename: X», «/* filename: X */»). 
func extractFilenameDirective(line string) (string, bool) {
	rest := strings.TrimSpace(line)
	matched := false
	for _, p := range commentPrefixes {
		if strings.HasPrefix(rest, p) {
			rest = strings.TrimSpace(rest[len(p):])
			matched = true
			break
		}
	}
	const key = "filename:"
	if !matched || !strings.HasPrefix(strings.ToLower(rest), key) {
		return "", false
	}
	name := strings.TrimSpace(rest[len(key):])
	name = strings.TrimSpace(strings.TrimSuffix(strings.TrimSuffix(name, "*/"), "-->"))
	return name, name != ""
}

// ErrPathTraversal — имя файла из ответа LLM (или его symlink) вышло
// за пределы целевой директории. Sentinel для errors.Is: TUI и вызывающий
// код могут отличить атаку на пути от прочих ошибок записи.
var ErrPathTraversal = errors.New("app: path traversal: путь выходит за пределы директории")

// safeJoin объединяет директорию и имя файла, защищая от path traversal
// в именах файлов, присланных LLM. Три уровня защиты:
//
//  1. Лексический: абсолютные пути и «..» запрещены (filepath.Clean + Join).
//  2. OS-уровень: зарезервированные имена устройств Win32 (CON, PRN, AUX,
//     NUL, COM1–COM9, LPT1–LPT9) и недопустимые символы имени — иначе
//     запись падает или «уходит в устройство» непредсказуемо (см.
//     validateFileName).
//  3. Symlink-уровень: ближайший существующий предок результата резолвится
//     через filepath.EvalSymlinks, и вычисленный путь проверяется на
//     containment в dir — файл или подкаталог, оказавшийся symlink'ом на
//     цель ВНЕ dir (созданный злоумышленником/промптом до генерации),
//     отклоняется с ErrPathTraversal. Сам файл может ещё не существовать,
//     поэтому проверяется ближайший существующий предок.
func safeJoin(dir, filename string) (string, error) {
	clean := filepath.Clean(strings.TrimSpace(filename))

	if clean == "" || clean == "." || filepath.IsAbs(clean) ||
		clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("app: небезопасное имя файла %q: %w", filename, ErrPathTraversal)
	}

	// OS-уровень: зарезервированные имена устройств и недопустимые
	// символы — до Join/WriteFile, ошибка та же (ErrPathTraversal),
	// поэтому GenerateCode обрабатывает её как обычно.
	if err := validateFileName(clean, runtime.GOOS); err != nil {
		return "", err
	}

	joined := filepath.Join(dir, clean)

	// Разрешаем symlink'и у ближайшего существующего предка и у базовой
	// директории, и у целевого пути: сам файл (и даже dir) может ещё не
	// существовать, но промежуточная директория может быть symlink'ом.
	base := resolveExisting(dir)
	resolved := resolveExisting(joined)
	rel, relErr := filepath.Rel(base, resolved)
	if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("app: файл %q выходит за пределы %q (symlink): %w",
			filename, dir, ErrPathTraversal)
	}

	return joined, nil
}

// windowsReservedNames — зарезервированные имена устройств Win32: файл
// с таким базовым именем (до ПЕРВОЙ точки, регистронезависимо) открылся
// бы как устройство, а не как файл на диске (NUL — «пустотное» устройство,
// COM1–COM9 / LPT1–LPT9 — порты). COM10/LPT10 и более длинные имена
// не зарезервированы.
var windowsReservedNames = buildWindowsReservedNames()

func buildWindowsReservedNames() map[string]bool {
	m := make(map[string]bool, 22)
	for _, n := range []string{"CON", "PRN", "AUX", "NUL"} {
		m[n] = true
	}
	for i := 1; i <= 9; i++ {
		m[fmt.Sprintf("COM%d", i)] = true
		m[fmt.Sprintf("LPT%d", i)] = true
	}
	return m
}

// validateFileName проверяет имя файла (относительный путь, уже
// Clean'нутый) на уровне ОС целевой платформы goos:
//
//   - управляющие символы (0x00–0x1F, 0x7F) — запрещены на любой ОС
//     (NUL-байт, ANSI-эскапы, переводы строк в имени);
//   - goos == "windows": дополнительно символы < > : " | ? * (разделители
//     к этому моменту отсечены Clean'ом, перечислены для полноты) и
//     хвостовая точка/пробел в сегменте пути — Win32 молча отбрасывает
//     их, и файл «записался бы под другим именем»;
//   - goos == "windows": зарезервированные имена устройств (CON, PRN,
//     AUX, NUL, COM1–COM9, LPT1–LPT9) в базовом имени КАЖДОГО сегмента
//     пути (до первой точки, регистронезависимо) — запись такого «файла»
//     ушла бы в устройство.
//
// При провале возвращается та же ошибка, что и на лексическом уровне
// safeJoin, — вызывающий код (GenerateCode) обрабатывает её как обычно.
// goos — параметр (а не зашитый runtime.GOOS), чтобы правила можно было
// тестировать детерминированно на любой хост-ОС; safeJoin передаёт
// runtime.GOOS.
func validateFileName(path, goos string) error {
	unsafe := fmt.Errorf("app: небезопасное имя файла %q: %w", path, ErrPathTraversal)

	for _, r := range path {
		if r < 0x20 || r == 0x7f {
			return unsafe
		}
		if goos == "windows" {
			switch r {
			case '<', '>', ':', '"', '|', '?', '*':
				return unsafe
			}
		}
	}
	if goos != "windows" {
		return nil
	}

	for _, seg := range strings.Split(filepath.ToSlash(path), "/") {
		if seg == "" {
			continue
		}
		if last := seg[len(seg)-1]; last == ' ' || last == '.' {
			return unsafe // Win32 отбрасывает хвостовые точку/пробел
		}
		stem := seg
		if i := strings.IndexByte(stem, '.'); i >= 0 {
			stem = stem[:i] // до первой точки — семантика Win32
		}
		if windowsReservedNames[strings.ToUpper(stem)] {
			return unsafe
		}
	}
	return nil
}

// resolveExisting возвращает абсолютный путь с разрешёнными symlink'ами:
// ближайший существующий предок резолвится через EvalSymlinks, а ещё не
// созданный «хвост» дописывается как есть.
func resolveExisting(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = filepath.Clean(path)
	}
	tail := ""
	cur := abs
	for {
		if resolved, rerr := filepath.EvalSymlinks(cur); rerr == nil {
			return filepath.Join(resolved, tail)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs
		}
		tail = filepath.Join(filepath.Base(cur), tail)
		cur = parent
	}
}
