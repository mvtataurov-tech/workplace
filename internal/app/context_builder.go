package app

import (
	"fmt"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/mvtataurov-tech/workplace/internal/domain"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// DefaultMaxTokens — лимит токенов контекста по умолчанию.
const DefaultMaxTokens = 8000

// Приоритеты секций контекста при обрезке (больше — важнее).
// По спецификации: Story > Architecture > Requirements; исходный код —
// самый первый кандидат на удаление.
const (
	priorityStory        = 30
	priorityArchitecture = 20
	priorityRequirements = 10
	prioritySource       = 5
)

// contextSource — необходимый ContextBuilder набор методов хранилища.
type contextSource interface {
	ListByStage(stage domain.Stage) ([]*domain.Artifact, error)
	Load(id string) (*domain.Artifact, error)
}

// contextPart — секция контекста с приоритетом для обрезки.
type contextPart struct {
	title    string
	content  string
	priority int

	// tokenCount — кэш оценки длины секции (title + content) в токенах.
	// truncatePartsWith вычисляет его один раз на входе и далее поддерживает
	// инкрементально при усечении отдельной секции, что даёт O(N) вместо
	// пересчёта суммы длин ВСЕХ частей на каждой итерации (O(N²)).
	tokenCount int
}

// ContextBuilder собирает промпт (сообщения LLM) из артефактов проекта
// с учётом лимита токенов.
type ContextBuilder struct {
	store      contextSource
	maxTokens  int      // суммарный лимит токенов контекста
	sourceDir  string   // директория с исходным кодом (опционально)
	sourceExts []string // расширения файлов исходного кода (по умолчанию .go)

	// codeAnalyzer — сервис AST-анализа проекта (Day 27, Brownfield).
	// nil — анализ отключён; включается через ContextOptions.EnableASTAnalysis.
	codeAnalyzer *CodeAnalyzerService

	ext *externalState // внешний источник (Jira/Confluence), nil — отключён

	tokenizer Tokenizer       // подсчёт токенов (по умолчанию RuneTokenizer)
	cache     *fileTokenCache // кэш токенов файлов с инвалидацией по mtime/size

	reportMu   sync.Mutex
	lastReport ContextReport // отчёт последней сборки BuildForStory/BuildForStage
}

// NewContextBuilder создаёт сборщик контекста с дефолтным лимитом токенов.
// Необязательный второй аргумент — токенизатор (по умолчанию RuneTokenizer:
// одна руна ≈ один токен). Для точного BPE-подсчёта передайте
// TiktokenTokenizer (NewTiktokenTokenizer / TokenizerFromEnv) либо подмените
// его позже через SetTokenizer.
func NewContextBuilder(store contextSource, tokenizer ...Tokenizer) *ContextBuilder {
	var tk Tokenizer = RuneTokenizer{}
	if len(tokenizer) > 0 && tokenizer[0] != nil {
		tk = tokenizer[0]
	}
	return &ContextBuilder{
		store:     store,
		maxTokens: DefaultMaxTokens,
		tokenizer: tk,
		cache:     newFileTokenCache(),
	}
}

// SetMaxTokens задаёт лимит токенов контекста.
func (b *ContextBuilder) SetMaxTokens(n int) {
	if n > 0 {
		b.maxTokens = n
	}
}

// SetSourceDir задаёт директорию с исходным кодом для контекста историй.
func (b *ContextBuilder) SetSourceDir(dir string) {
	b.sourceDir = dir
}

// SetSourceExtensions задаёт расширения файлов исходного кода, которые
// попадают в контекст (например, ".py"). Пустой список — вернуть .go.
func (b *ContextBuilder) SetSourceExtensions(exts []string) {
	b.sourceExts = append([]string(nil), exts...)
}

// SetCodeAnalyzer задаёт сервис AST-анализа проекта (карта ProjectMap).
// При включённом ContextOptions.EnableASTAnalysis BuildForStory обогащает
// системный промпт компактной картой проекта и использует её для умного
// отбора файлов: если история упоминает имя функции/типа, полный исходный
// код загружается только из содержащего его файла.
func (b *ContextBuilder) SetCodeAnalyzer(svc *CodeAnalyzerService) {
	b.codeAnalyzer = svc
}

// BuildForStage собирает контекст для этапа: системный промпт +
// все артефакты этапа.
//
// Обрезка и подсчёт токенов выполняются токенизатором билдера (точным —
// после ROAD-07). Итог сборки сохраняется в ContextReport (LastReport):
// UsedTokens/MaxTokens — метрика «использовано токенов» для прогресс-бара
// и логов, Sections — режим каждой секции артефакта.
func (b *ContextBuilder) BuildForStage(stage domain.Stage) ([]llm.Message, error) {
	artifacts, err := b.store.ListByStage(stage)
	if err != nil {
		return nil, fmt.Errorf("app: чтение артефактов этапа %q: %w", stage, err)
	}

	artifacts = b.withExternal(artifacts)
	parts := make([]contextPart, 0, len(artifacts))
	for _, a := range artifacts {
		parts = append(parts, contextPart{
			title:    a.Title,
			content:  a.Content,
			priority: priorityRequirements,
		})
	}

	system := fmt.Sprintf(
		"Ты — помощник по этапу жизненного цикла «%s». Ниже артефакты этого этапа.",
		stage,
	)

	count := b.tokenizer.Count

	// Предварительная обрезка по оценке (title+content); финальная проверка
	// выполняется ниже по фактическому числу токенов сообщения — BPE-счётчик
	// не аддитивен, оценка может отличаться на несколько токенов заголовка.
	truncated := truncatePartsWith(count, parts, b.maxTokens-count(system))

	messages := make([]llm.Message, 0, len(truncated)+1)
	messages = append(messages, llm.Message{Role: "system", Content: system})

	used := count(system)
	sections := make([]SectionReport, 0, len(truncated))
	for _, p := range truncated {
		if strings.TrimSpace(p.content) == "" {
			continue // пустые секции пропускаем
		}
		content := fmt.Sprintf("### %s\n\n%s", p.title, p.content)
		cost := count(content)
		mode := ModeFull
		if strings.HasSuffix(p.content, truncMarker) {
			mode = ModeTruncated
		}
		if used+cost > b.maxTokens {
			// Не поместилось — помечаем пропущенной (бюджет исчерпан).
			sections = append(sections, SectionReport{Name: p.title, Mode: ModeOmitted})
			continue
		}
		messages = append(messages, llm.Message{Role: "user", Content: content})
		used += cost
		sections = append(sections, SectionReport{Name: p.title, Mode: mode, Tokens: cost})
	}

	b.storeReport(ContextReport{MaxTokens: b.maxTokens, UsedTokens: used, Sections: sections})
	return messages, nil
}

// assembleMessages собирает сообщения LLM из системного промпта и секций,
// предварительно обрезав секции под лимит токенов (руновая эвристика).
//
// Сохранена для обратной совместимости; BuildForStage использует
// токенизатор билдера напрямую.
func assembleMessages(system string, parts []contextPart, maxTokens int) []llm.Message {
	return assembleMessagesWith(estimateTokens, system, parts, maxTokens)
}

// assembleMessagesWith — то же, что assembleMessages, но с произвольным
// счётчиком токенов.
func assembleMessagesWith(count func(string) int, system string, parts []contextPart, maxTokens int) []llm.Message {
	// Бюджет считаем за вычетом системного промпта.
	parts = truncatePartsWith(count, parts, maxTokens-count(system))

	messages := make([]llm.Message, 0, len(parts)+1)
	messages = append(messages, llm.Message{Role: "system", Content: system})

	for _, p := range parts {
		if strings.TrimSpace(p.content) == "" {
			continue // пустые секции пропускаем
		}
		messages = append(messages, llm.Message{
			Role:    "user",
			Content: fmt.Sprintf("### %s\n\n%s", p.title, p.content),
		})
	}
	return messages
}

// truncMarker — пометка об усечении секции.
const truncMarker = "\n…(обрезано)"

// truncateParts обрезает секции с наименьшим приоритетом (удваивая длину)
// до тех пор, пока суммарная оценка токенов не станет ≤ maxTokens.
// Счётчик — руновая эвристика estimateTokens (обратная совместимость).
func truncateParts(parts []contextPart, maxTokens int) []contextPart {
	return truncatePartsWith(estimateTokens, parts, maxTokens)
}

// truncatePartsWith обрезает секции с наименьшим приоритетом (удваивая длину)
// до тех пор, пока суммарная оценка токенов не станет ≤ maxTokens.
// Счётчик токенов — произвольный (токенизатор билдера или эвристика).
//
// Сложность O(N + усечённая длина):
//   - длины частей вычисляются одним проходом при входе и кэшируются
//     в tokenCount; при усечении секции сумма обновляется инкрементально;
//   - выбор секции с наименьшим приоритетом кэшируется между итерациями:
//     пока выбранная секция непуста, полный скан вернул бы её же (минимум
//     по приоритетам не растёт — части только уменьшаются, а пустые
//     секции «не оживают»), поэтому полный скан выполняется лишь когда
//     кэшированная секция обнулилась. Результат выбора побитово совпадает
//     с полным сканом на каждой итерации (см. TestTruncatePartsEquivalence).
func truncatePartsWith(count func(string) int, parts []contextPart, maxTokens int) []contextPart {
	// Единичная инициализация длин: O(N) вместо пересчёта на каждой итерации.
	// Кэш заполняется и при maxTokens <= 0 (no-op), чтобы tokenCount всегда
	// был согласован с содержимым секции.
	sum := 0
	for i := range parts {
		parts[i].tokenCount = count(parts[i].title) + count(parts[i].content)
		sum += parts[i].tokenCount
	}
	if maxTokens <= 0 {
		return parts
	}

	// setContent заменяет содержимое секции и инкрементально обновляет сумму.
	setContent := func(i int, content string) {
		sum -= parts[i].tokenCount
		parts[i].content = content
		parts[i].tokenCount = count(parts[i].title) + count(content)
		sum += parts[i].tokenCount
	}

	// idx — кэш выбранной секции между итерациями (см. комментарий выше).
	idx, minPriority := -1, 0

	for sum > maxTokens {
		if idx == -1 || strings.TrimSpace(parts[idx].content) == "" {
			// Полный скан: ищем непустую секцию с наименьшим приоритетом.
			idx, minPriority = -1, 0
			for i := range parts {
				if strings.TrimSpace(parts[i].content) == "" {
					continue
				}
				if idx == -1 || parts[i].priority < minPriority {
					idx, minPriority = i, parts[i].priority
				}
			}
		}
		if idx == -1 {
			break // все секции пустые — дальше обрезать нечего
		}

		// Пометку убираем перед повторным усечением, чтобы длина
		// секции строго убывала (иначе цикл становится бесконечным).
		runes := []rune(strings.TrimSuffix(parts[idx].content, truncMarker))
		if len(runes) <= 2*utf8.RuneCountInString(truncMarker) {
			setContent(idx, "") // совсем маленькая — удаляем
			continue
		}
		// Усекаем секцию вдвое с пометкой. Суммарная работа удвоений
		// геометрически убывает (L + L/2 + L/4 + … = O(L)).
		setContent(idx, string(runes[:len(runes)/2])+truncMarker)
	}

	return parts
}

// estimateTokens — грубая оценка количества токенов: одна руна ≈ один токен
// (консервативная эвристика без токенизатора).
func estimateTokens(s string) int {
	return utf8.RuneCountInString(s)
}

// UsagePercent возвращает долю бюджета токенов, израсходованную последней
// сборкой (0..1; > 1 — лимит превышен). Предназначена для прогресс-бара
// и метрик «использовано токенов».
func (r ContextReport) UsagePercent() float64 {
	if r.MaxTokens <= 0 {
		return 0
	}
	return float64(r.UsedTokens) / float64(r.MaxTokens)
}

// joinArtifactContents склеивает содержимое нескольких артефактов с
// заголовками.
func joinArtifactContents(artifacts []*domain.Artifact) string {
	var b strings.Builder
	for _, a := range artifacts {
		fmt.Fprintf(&b, "## %s\n\n%s\n\n", a.Title, a.Content)
	}
	return b.String()
}
