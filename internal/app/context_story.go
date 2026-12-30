package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/parser"
)

// ContextPriority — компонент контекста истории. Порядок в
// ContextOptions.Priority — от важнейшего к наименее важному:
// при нехватке токенов обрезается с конца.
type ContextPriority int

const (
	Story        ContextPriority = iota + 1 // текущая история — никогда не обрезается
	Architecture                            // артефакты архитектуры
	Requirements                            // артефакты требований
	Code                                    // файлы исходного кода
)

// String — название компонента.
func (p ContextPriority) String() string {
	switch p {
	case Story:
		return "story"
	case Architecture:
		return "architecture"
	case Requirements:
		return "requirements"
	case Code:
		return "code"
	}
	return fmt.Sprintf("priority(%d)", int(p))
}

// DefaultPriority — порядок приоритетов по умолчанию.
var DefaultPriority = []ContextPriority{Story, Architecture, Requirements, Code}

// ContextOptions — параметры сборки контекста истории.
type ContextOptions struct {
	// MaxTokens — лимит токенов всего контекста (0 → лимит билдера).
	MaxTokens int

	// Priority — компоненты от важнейшего к наименее важному.
	// Пусто → DefaultPriority. Если список задан, в контекст входят
	// только перечисленные компоненты (так компонент можно отключить);
	// Story включается всегда, даже если не указана.
	Priority []ContextPriority

	// EnableASTAnalysis — использовать AST-анализ проекта (Day 27):
	// компактная карта ProjectMap добавляется в системный промпт, а если
	// история упоминает имена функций/типов из карты, полный исходный код
	// загружается только из содержащих их файлов. Требует
	// SetCodeAnalyzer и SetSourceDir; иначе молча отключается.
	EnableASTAnalysis bool

	// MaxFilesToScan — максимум файлов проекта, попадающих в срез
	// fileList до чтения их содержимого (0 → maxFilesToScan). В срез
	// сначала включаются файлы, явно упомянутые в истории (в порядке
	// упоминания), затем остальные по алфавиту; избыток не читается с
	// диска и не занимает память. Защита от OOM на репозиториях с
	// десятками тысяч файлов: ограничение применяется ПОСЛЕ ранжирования,
	// поэтому логику приоритетов (упоминание → путь) не меняет.
	MaxFilesToScan int
}

// ErrStoryTooLarge — история (вместе с системным промптом) не помещается
// в лимит токенов. История никогда не обрезается, поэтому сборка
// завершается ошибкой, а не тихо превышает лимит.
var ErrStoryTooLarge = errors.New("app: история не помещается в лимит токенов")

// Параметры обрезки.
const (
	// minPartialTokens — минимальный остаток бюджета, при котором
	// имеет смысл включать файл частично.
	minPartialTokens = 32

	// maxContextFiles — максимум файлов кода в контексте.
	maxContextFiles = 20

	// maxFilesToScan — максимум файлов в срезе fileList, попадающем
	// под чтение и оценку (BuildForStory/BuildForStalkerChat). На
	// репозиториях с десятками тысяч файлов этот предел не даёт
	// загрузить содержимое ВСЕХ файлов в память до начала усечения
	// (защита от OOM): срез заполняется сначала файлами, явно упомянутыми
	// в истории (в порядке упоминания), затем остальными по алфавиту, а
	// остаток не читается вовсе. Переопределяется через
	// ContextOptions.MaxFilesToScan.
	maxFilesToScan = 2000

	summaryMarker = "\n…(кратко)"
	codeMarker    = "\n// …(обрезано)"
	textMarker    = "\n…(обрезано)"
)

// Режимы включения компонента в отчёте.
const (
	ModeFull      = "full"      // включён полностью
	ModeSummary   = "summary"   // только краткое содержание
	ModeTruncated = "truncated" // обрезан до бюджета
	ModePartial   = "partial"   // код: часть файлов / часть файла
	ModeOmitted   = "omitted"   // не поместился или отсутствует
)

// SectionReport — что стало с компонентом контекста.
type SectionReport struct {
	Name   string
	Mode   string
	Tokens int // токенов в итоговом сообщении (0 для omitted)
}

// FileReport — что стало с файлом кода.
type FileReport struct {
	Path     string
	Relevant bool // упомянут в истории
	Mode     string
	Tokens   int // токенов файла целиком (из кэша)
}

// ContextReport — отчёт последней сборки: делает обрезку наблюдаемой
// и проверяемой.
type ContextReport struct {
	MaxTokens  int
	UsedTokens int
	Sections   []SectionReport
	Files      []FileReport
}

// LastReport возвращает отчёт последнего вызова BuildForStory.
func (b *ContextBuilder) LastReport() ContextReport {
	b.reportMu.Lock()
	defer b.reportMu.Unlock()
	return b.lastReport
}

// CacheStats — статистика кэша токенов файлов (попадания / промахи).
func (b *ContextBuilder) CacheStats() (hits, misses int) { return b.cache.stats() }

// InvalidateCache сбрасывает кэш токенов файла; пустой path — весь кэш.
// Обычно не нужен: запись сама инвалидируется при изменении файла.
func (b *ContextBuilder) InvalidateCache(path string) { b.cache.invalidate(path) }

// SetTokenizer подменяет токенизатор и сбрасывает кэш (счётчики
// прежнего токенизатора недействительны).
func (b *ContextBuilder) SetTokenizer(tk Tokenizer) {
	if tk == nil {
		return
	}
	b.tokenizer = tk
	b.cache.invalidate("")
}

// BuildForStory собирает контекст реализации истории:
// системный промпт + Story + Architecture + Requirements + код.
//
// Защита от prompt injection: системный промпт содержит инструкцию
// изоляции данных (guardInstruction), а всё содержимое из ArtifactStore
// и файловой системы (история, требования, архитектура, код) оборачивается
// в контейнер <project_files>…</project_files>. Стоимость обёрток учтена
// в бюджете (fixed и заголовки fitText/fitCode).
//
// Алгоритм (детерминированный):
//  1. Story и системный промпт включаются полностью и вычитаются из
//     бюджета; не помещаются — ErrStoryTooLarge.
//  2. Остаток раздаётся компонентам сверху вниз по Priority. Каждый
//     получает не больше, чем ему нужно целиком.
//  3. Архитектура и требования, не поместившись, заменяются кратким
//     содержанием (заголовки + первый абзац раздела), а если и оно
//     велико — обрезаются до бюджета.
//  4. Файлы кода ранжируются: упомянутые в истории (в порядке
//     упоминания), затем их зависимости (BFS глубиной до
//     maxDependencyDepth через DependencyAnalyzer — по умолчанию
//     RegexDependencyAnalyzer), затем остальные по пути. Список fileList
//     ограничивается maxFilesToScan (ContextOptions.MaxFilesToScan) ЕЩЁ ДО
//     чтения содержимого — защита от OOM на репозиториях с десятками
//     тысяч файлов. Файл включается целиком, иначе — частично (если
//     остаток ≥ minPartialTokens), иначе пропускается.
//
// Итоговая сумма токенов проверяется токенизатором и не превышает лимит.
//
// AST-анализ (EnableASTAnalysis + SetCodeAnalyzer): карта ProjectMap
// добавляется в начало системного промпта блоком [PROJECT STRUCTURE MAP],
// а если история упоминает имена функций/типов, объявленные в конкретных
// файлах, полный исходный код грузится только из этих файлов — остальные
// не загружаются вовсе (экономия тысяч токенов на Brownfield-проектах).
func (b *ContextBuilder) BuildForStory(storyID string, opts ...ContextOptions) ([]llm.Message, error) {
	var o ContextOptions
	if len(opts) > 0 {
		o = opts[0]
	}
	maxTokens := o.MaxTokens
	if maxTokens <= 0 {
		maxTokens = b.maxTokens
	}
	order := normalizePriority(o.Priority)

	story, err := b.store.Load(storyID)
	if err != nil {
		return nil, fmt.Errorf("app: загрузка истории %q: %w", storyID, err)
	}
	if story.Type != domain.ArtifactStory {
		return nil, fmt.Errorf("app: артефакт %q не является историей (тип %q)", storyID, story.Type)
	}

	// Карта проекта (Brownfield): строится/обновляется один раз за сборку.
	var astMap *parser.ProjectMap
	if o.EnableASTAnalysis && b.codeAnalyzer != nil {
		astMap = b.loadProjectMap()
	}

	system := "Ты — разработчик. Реализуй историю с учётом требований и архитектуры проекта."
	if block := b.projectMapBlock(astMap, maxTokens); block != "" {
		system = "[PROJECT STRUCTURE MAP]\n" + block +
			"\nUse this map to understand where to place new code or which functions to call.\n\n" +
			system
	}
	// Инструкция изоляции данных — в системный промпт; история из
	// ArtifactStore — данные в контейнере <project_files>.
	system = guardSystemPrompt(system)
	storyMsg := wrapProjectFiles(renderSection("История: "+story.Title, b.content(story)))

	fixed := b.tokenizer.Count(system) + b.tokenizer.Count(storyMsg)
	if fixed > maxTokens {
		return nil, fmt.Errorf("%w: нужно %d токенов, лимит %d", ErrStoryTooLarge, fixed, maxTokens)
	}

	// Исходные данные компонентов (читаются один раз).
	in := b.gatherInputs(order, story, astMap, o.MaxFilesToScan)

	// Сборка; при расхождении оценки и фактического подсчёта (токенизатор
	// не аддитивен) бюджет уменьшается на перерасход и сборка повторяется.
	shrink := 0
	for attempt := 0; attempt < 8; attempt++ {
		res := b.allocate(order, in, maxTokens-fixed-shrink)

		messages := []llm.Message{{Role: "system", Content: system}, {Role: "user", Content: storyMsg}}
		messages = append(messages, res.messages...)

		total := 0
		for _, m := range messages {
			total += b.tokenizer.Count(m.Content)
		}
		if total <= maxTokens {
			b.storeReport(ContextReport{
				MaxTokens: maxTokens, UsedTokens: total,
				Sections: append([]SectionReport{{Name: Story.String(), Mode: ModeFull, Tokens: b.tokenizer.Count(storyMsg)}}, res.sections...),
				Files:    res.files,
			})
			return messages, nil
		}
		shrink += total - maxTokens
	}
	return nil, fmt.Errorf("app: не удалось уложить контекст истории %q в %d токенов", storyID, maxTokens)
}

func (b *ContextBuilder) storeReport(r ContextReport) {
	b.reportMu.Lock()
	b.lastReport = r
	b.reportMu.Unlock()
}

// normalizePriority возвращает порядок компонентов без дублей и без Story
// (Story всегда первая и обрабатывается отдельно).
func normalizePriority(p []ContextPriority) []ContextPriority {
	if len(p) == 0 {
		p = DefaultPriority
	}
	seen := map[ContextPriority]bool{Story: true}
	var out []ContextPriority
	for _, c := range p {
		if !seen[c] && c >= Architecture && c <= Code {
			seen[c] = true
			out = append(out, c)
		}
	}
	return out
}

// contextInputs — данные компонентов до обрезки.
type contextInputs struct {
	arch, req string // тексты артефактов ("" — нет)
	files     []rankedFile
	storyText string
}

type rankedFile struct {
	path     string // полный путь
	relevant bool
}

// gatherInputs подготавливает данные компонентов. scanLimit — предел
// размера среза fileList, читаемого с диска (0 → maxFilesToScan);
// прокидывается из ContextOptions.MaxFilesToScan.
func (b *ContextBuilder) gatherInputs(order []ContextPriority, story *domain.Artifact, astMap *parser.ProjectMap, scanLimit int) contextInputs {
	var in contextInputs
	in.storyText = story.Title + "\n" + story.Content // поиск файлов — по локальному тексту

	for _, c := range order {
		switch c {
		case Architecture:
			if list, err := b.store.ListByStage(domain.StageArchitecture); err == nil && len(list) > 0 {
				in.arch = joinArtifactContents(b.withExternal(list))
			}
		case Requirements:
			if list, err := b.store.ListByStage(domain.StageRequirements); err == nil && len(list) > 0 {
				in.req = joinArtifactContents(b.withExternal(list))
			}
		case Code:
			in.files = b.rankFilesInWithLimit(b.sourceDir, in.storyText, scanLimit)
			// Умный отбор по AST-карте: если история упоминает имена
			// функций/типов, в контекст попадают только их файлы.
			if astMap != nil {
				in.files = applyASTSelection(in.files, astMap, in.storyText)
			}
		}
	}
	return in
}

// rankFiles возвращает файлы с расширениями sourceExts (по умолчанию *.go) из sourceDir в порядке релевантности:
// сначала упомянутые в истории, затем остальные по пути. Ограничение сканирования — maxFilesToScan.
func (b *ContextBuilder) rankFiles(storyText string) []rankedFile {
	return b.rankFilesIn(b.sourceDir, storyText)
}

// rankFilesIn — rankFiles для произвольной директории (режим «Сталкер»
// передаёт текущий каталог чата, а не sourceDir проекта).
// Предел сканирования — по умолчанию (maxFilesToScan).
func (b *ContextBuilder) rankFilesIn(dir, storyText string) []rankedFile {
	return b.rankFilesInWithLimit(dir, storyText, 0)
}

// rankFilesInWithLimit — ранжирование файлов с явным пределом среза
// fileList, попадающего под чтение и оценку (scanLimit ≤ 0 →
// maxFilesToScan).
//
// Порядок ранжирования (три шага):
//
//   - Шаг А: файлы, явно упомянутые в истории (в порядке упоминания);
//   - Шаг Б: файлы, от которых зависят упомянутые файлы (BFS глубиной до
//     maxDependencyDepth через DependencyAnalyzer — по умолчанию
//     RegexDependencyAnalyzer с корнем dir). Ошибки анализа игнорируются,
//     число парсингов ограничено maxDependencyParses;
//   - Шаг В: остальные файлы по алфавиту (прежняя логика).
//
// Пределы (scanLimit, maxContextFiles) применяются ПОСЛЕ ранжирования,
// поэтому не нарушают логику приоритетов: компоненты сохраняют
// относительный порядок, теряется лишь «хвост». Содержимое файлов
// (cache.count / os.ReadFile в fitCode) читается только для файлов
// усечённого среза — это и есть защита от OOM на репозиториях с десятками
// тысяч файлов.
func (b *ContextBuilder) rankFilesInWithLimit(dir, storyText string, scanLimit int) []rankedFile {
	if dir == "" {
		return nil
	}
	exts := b.sourceExts
	if len(exts) == 0 {
		exts = []string{".go"}
	}
	var matches []string
	for _, ext := range exts {
		found, err := filepath.Glob(filepath.Join(dir, "*"+ext))
		if err == nil {
			matches = append(matches, found...)
		}
	}
	if len(matches) == 0 {
		return nil
	}
	sort.Strings(matches)

	mentioned := mentionedFiles(storyText, matches)
	isRel := make(map[string]bool, len(mentioned))
	for _, m := range mentioned {
		isRel[m] = true
	}

	ranked := make([]rankedFile, 0, len(matches))

	// Шаг А: файлы, явно упомянутые в истории.
	for _, m := range mentioned {
		ranked = append(ranked, rankedFile{path: m, relevant: true})
	}

	// Шаг Б: зависимости упомянутых файлов (BFS, глубина ≤ 2). Зависимый
	// файл, уже присутствующий в общем списке matches, промоутится на эту
	// позицию из алфавитного хвоста; known — только уже ранжированные
	// (упомянутые) файлы.
	mentionedSet := make(map[string]bool, len(mentioned))
	for _, m := range mentioned {
		mentionedSet[m] = true
	}
	var depAdded map[string]bool
	if len(mentioned) > 0 {
		if deps := expandDependencies(b.dependencyAnalyzerFor(dir), mentioned, exts, mentionedSet); len(deps) > 0 {
			depAdded = make(map[string]bool, len(deps))
			for _, rf := range deps {
				if depAdded[rf.path] {
					continue
				}
				depAdded[rf.path] = true
				ranked = append(ranked, rf)
			}
		}
	}

	// Шаг В: остальные файлы по алфавиту (старая логика).
	for _, m := range matches {
		if !isRel[m] && (depAdded == nil || !depAdded[m]) {
			ranked = append(ranked, rankedFile{path: m})
		}
	}

	// Ленивая загрузка: обрезаем fileList до чтения содержимого —
	// сначала упомянутые в истории, затем остальные по алфавиту.
	if scanLimit <= 0 {
		scanLimit = maxFilesToScan
	}
	if len(ranked) > scanLimit {
		ranked = ranked[:scanLimit]
	}
	if len(ranked) > maxContextFiles {
		ranked = ranked[:maxContextFiles]
	}
	return ranked
}

// --- AST-анализ проекта (Day 27, Brownfield) -----------------------------------------

// loadProjectMap строит/обновляет карту проекта через сервис анализа.
// Ошибки не фатальны: недоступная директория или сбой анализа просто
// отключают обогащение промпта (сборка контекста продолжается как раньше).
func (b *ContextBuilder) loadProjectMap() *parser.ProjectMap {
	if b.sourceDir == "" || b.codeAnalyzer == nil {
		return nil
	}
	if err := b.codeAnalyzer.EnsureMapUpdated(b.sourceDir); err != nil {
		return nil
	}
	pmap, err := b.codeAnalyzer.GetProjectMap()
	if err != nil {
		return nil
	}
	return pmap
}

// projectMapBlock — текстовое представление карты проекта для системного
// промпта. Ограничивается до 1/5 бюджета (не ниже 64 токенов), чтобы
// «оглавление» не съедало токены, предназначенные коду и требованиям.
func (b *ContextBuilder) projectMapBlock(pmap *parser.ProjectMap, maxTokens int) string {
	if pmap == nil || len(pmap.Files) == 0 {
		return ""
	}
	block := strings.TrimSpace(pmap.ToLLMPrompt())

	limit := maxTokens / 5
	if limit < 64 {
		limit = 64
	}
	if b.tokenizer.Count(block) > limit {
		block = b.truncateToTokens(block, limit, textMarker)
	}
	return block
}

// applyASTSelection — умный отбор файлов по ProjectMap: если история
// упоминает имена функций/типов, объявленные в конкретных файлах, полный
// исходный код грузится только из этих файлов (остальные не загружаются
// вовсе). Символы не упомянуты — классическое ранжирование rankFiles.
func applyASTSelection(files []rankedFile, pmap *parser.ProjectMap, storyText string) []rankedFile {
	if pmap == nil || len(files) == 0 {
		return files
	}

	symbolFiles := make(map[string]bool)
	for _, p := range pmap.FilesMentioning(storyText) {
		symbolFiles[filepath.Clean(p)] = true
	}
	if len(symbolFiles) == 0 {
		return files // символов в истории нет — обычное ранжирование
	}

	out := make([]rankedFile, 0, len(files))
	for _, f := range files {
		if symbolFiles[filepath.Clean(f.path)] {
			f.relevant = true
			out = append(out, f)
		}
	}
	return out
}

// allocResult — итог раздачи бюджета.
type allocResult struct {
	messages []llm.Message
	sections []SectionReport
	files    []FileReport
}

// allocate раздаёт бюджет компонентам по приоритету.
func (b *ContextBuilder) allocate(order []ContextPriority, in contextInputs, budget int) allocResult {
	var res allocResult

	for _, c := range order {
		switch c {
		case Architecture, Requirements:
			title, text := "Архитектура", in.arch
			if c == Requirements {
				title, text = "Требования", in.req
			}
			if strings.TrimSpace(text) == "" {
				res.sections = append(res.sections, SectionReport{Name: c.String(), Mode: ModeOmitted})
				continue
			}
			content, mode := b.fitText(title, text, budget)
			if content == "" {
				res.sections = append(res.sections, SectionReport{Name: c.String(), Mode: ModeOmitted})
				continue
			}
			// Артефакты этапа — данные: контейнер <project_files>.
			msg := wrapProjectFiles(renderSection(title, content))
			cost := b.tokenizer.Count(msg)
			budget -= cost
			res.messages = append(res.messages, llm.Message{Role: "user", Content: msg})
			res.sections = append(res.sections, SectionReport{Name: c.String(), Mode: mode, Tokens: cost})

		case Code:
			msg, mode, files := b.fitCode(in.files, budget)
			res.files = append(res.files, files...)
			if msg == "" {
				res.sections = append(res.sections, SectionReport{Name: c.String(), Mode: ModeOmitted})
				continue
			}
			cost := b.tokenizer.Count(msg)
			budget -= cost
			res.messages = append(res.messages, llm.Message{Role: "user", Content: msg})
			res.sections = append(res.sections, SectionReport{Name: c.String(), Mode: mode, Tokens: cost})
		}
	}
	return res
}

// fitText вписывает текстовую секцию в бюджет: целиком → краткое
// содержание → обрезка. Пустая строка — секция не поместилась.
// Заголовок считается вместе с обёрткой <project_files>.
func (b *ContextBuilder) fitText(title, text string, budget int) (string, string) {
	header := b.tokenizer.Count(wrapProjectFiles(renderSection(title, "")))
	bodyBudget := budget - header
	if bodyBudget <= 0 {
		return "", ModeOmitted
	}
	if b.tokenizer.Count(wrapProjectFiles(renderSection(title, text))) <= budget {
		return text, ModeFull
	}

	summary := summarizeMarkdown(text)
	if summary+summaryMarker != text && b.tokenizer.Count(summary+summaryMarker) <= bodyBudget {
		return summary + summaryMarker, ModeSummary
	}
	cut := b.truncateToTokens(summary, bodyBudget, textMarker)
	if strings.TrimSpace(cut) == "" {
		return "", ModeOmitted
	}
	return cut, ModeTruncated
}

// fitCode вписывает файлы кода в бюджет (см. BuildForStory). Секция
// оборачивается в <project_files> — код из файловой системы это данные.
// Читает с диска только файлы усечённого (≤ maxFilesToScan) списка.
func (b *ContextBuilder) fitCode(files []rankedFile, budget int) (string, string, []FileReport) {
	var reports []FileReport
	if len(files) == 0 {
		return "", ModeOmitted, nil
	}

	header := b.tokenizer.Count(wrapProjectFiles(renderSection("Исходный код", "")))
	avail := budget - header

	var sb strings.Builder
	mode := ModeFull
	included := 0

	for _, f := range files {
		name := filepath.Base(f.path)
		tokens, content, loaded, err := b.cache.count(f.path, b.tokenizer)
		if err != nil {
			continue // файл исчез или нечитаем — пропускаем
		}
		rep := FileReport{Path: name, Relevant: f.relevant, Tokens: tokens, Mode: ModeOmitted}

		prefix := fmt.Sprintf("// filename: %s\n", name)
		overhead := b.tokenizer.Count(prefix) + b.tokenizer.Count("\n\n")
		readContent := func() (string, bool) {
			if loaded {
				return content, true
			}
			data, err := os.ReadFile(f.path)
			if err != nil {
				return "", false
			}
			return string(data), true
		}

		switch {
		case avail >= tokens+overhead:
			if text, ok := readContent(); ok {
				sb.WriteString(prefix + text + "\n\n")
				avail -= tokens + overhead
				rep.Mode = ModeFull
				included++
			}
		case avail-overhead-b.tokenizer.Count(codeMarker) >= minPartialTokens:
			if text, ok := readContent(); ok {
				room := avail - overhead
				cut := b.truncateToTokens(text, room, codeMarker)
				sb.WriteString(prefix + cut + "\n\n")
				avail -= b.tokenizer.Count(prefix) + b.tokenizer.Count(cut) + b.tokenizer.Count("\n\n")
				rep.Mode = ModePartial
				mode = ModePartial
				included++
			}
		}
		if rep.Mode == ModeOmitted {
			mode = ModePartial // часть файлов не вошла
		}
		reports = append(reports, rep)
	}

	if included == 0 {
		return "", ModeOmitted, reports
	}
	return wrapProjectFiles(renderSection("Исходный код", sb.String())), mode, reports
}

// truncateToTokens обрезает текст так, чтобы вместе с маркером он
// укладывался в budget токенов. Режет по рунам (бинарным поиском) и, если
// во второй половине префикса есть перевод строки, — по строке.
func (b *ContextBuilder) truncateToTokens(text string, budget int, marker string) string {
	if b.tokenizer.Count(text) <= budget {
		return text
	}
	if budget <= b.tokenizer.Count(marker) {
		return ""
	}
	runes := []rune(text)
	lo, hi := 0, len(runes) // наибольший n: Count(prefix(n)+marker) ≤ budget
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if b.tokenizer.Count(string(runes[:mid])+marker) <= budget {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	prefix := string(runes[:lo])
	if i := strings.LastIndex(prefix, "\n"); i > len(prefix)/2 {
		prefix = prefix[:i]
	}
	if strings.TrimSpace(prefix) == "" {
		return ""
	}
	return prefix + marker
}

// renderSection — формат сообщения секции (как у остальных сборщиков).
func renderSection(title, body string) string {
	return fmt.Sprintf("### %s\n\n%s", title, body)
}

// summarizeMarkdown оставляет заголовки и первый абзац после каждого
// заголовка (а также первый абзац текста до первого заголовка).
func summarizeMarkdown(text string) string {
	var out []string
	wantPara, inPara := true, false

	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "#"):
			out = append(out, line)
			wantPara, inPara = true, false
		case trimmed == "":
			if inPara {
				wantPara, inPara = false, false
				out = append(out, "")
			}
		case wantPara:
			out = append(out, line)
			inPara = true
		}
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// --- Релевантность файлов -----------------------------------------------------

// fileMentionRe — токены, похожие на имя файла: «main.go», «internal/app/x.go».
var fileMentionRe = regexp.MustCompile(`[A-Za-z0-9_./\\-]+\.[A-Za-z0-9]+`)

// GetRelevantFiles возвращает файлы из files, упомянутые в истории
// (заголовок + содержимое), в порядке первого упоминания. Совпадение —
// по полному пути или по хвосту пути на границе «/» («main.go» находит
// cmd/app/main.go, но не domain.go).
func (b *ContextBuilder) GetRelevantFiles(story domain.Story, files []string) []string {
	return mentionedFiles(story.Title+"\n"+story.Content, files)
}

func mentionedFiles(text string, files []string) []string {
	type hit struct {
		file string
		pos  int
	}
	first := make(map[string]int)

	for _, loc := range fileMentionRe.FindAllStringIndex(text, -1) {
		token := normalizeMention(text[loc[0]:loc[1]])
		for _, f := range files {
			norm := filepath.ToSlash(f)
			if norm == token || strings.HasSuffix(norm, "/"+token) {
				if _, seen := first[f]; !seen {
					first[f] = loc[0]
				}
			}
		}
	}

	hits := make([]hit, 0, len(first))
	for f, pos := range first {
		hits = append(hits, hit{f, pos})
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].pos != hits[j].pos {
			return hits[i].pos < hits[j].pos
		}
		return hits[i].file < hits[j].file
	})
	out := make([]string, len(hits))
	for i, h := range hits {
		out[i] = h.file
	}
	return out
}

func normalizeMention(tok string) string {
	tok = filepath.ToSlash(tok)
	tok = strings.TrimPrefix(tok, "./")
	return strings.Trim(tok, "./")
}
