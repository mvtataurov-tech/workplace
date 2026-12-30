package app

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

// newCl100k создаёт cl100k-токенизатор, пропуская тест, если словарь BPE
// недоступен (офлайн и пустой TIKTOKEN_CACHE_DIR).
func newCl100k(t *testing.T) *TiktokenTokenizer {
	t.Helper()
	tk, err := NewTiktokenTokenizer(TokenCl100k)
	if err != nil {
		t.Skipf("cl100k_base недоступен (нет сети/кэша): %v", err)
	}
	return tk
}

// --- Фабрика токенизаторов -------------------------------------------------

func TestNewDefaultTokenizerRune(t *testing.T) {
	for _, name := range []string{"", "rune", " RUNE ", TokenRune} {
		tk, err := NewDefaultTokenizer(name)
		require.NoErrorf(t, err, "name=%q", name)
		assert.IsTypef(t, RuneTokenizer{}, tk, "name=%q", name)
	}
}

func TestNewDefaultTokenizerUnknown(t *testing.T) {
	_, err := NewDefaultTokenizer("definitely-not-an-encoding")
	require.Error(t, err)
}

func TestTiktokenTokenizerCount(t *testing.T) {
	tk := newCl100k(t)

	assert.Equal(t, TokenCl100k, tk.Name())
	assert.Equal(t, 0, tk.Count(""))
	// "hello" + " world" — два токена в cl100k_base.
	assert.Equal(t, 2, tk.Count("hello world"))
	// Детерминизм: повторный подсчёт даёт тот же результат.
	assert.Equal(t, tk.Count("hello world"), tk.Count("hello world"))

	// Английский текст: BPE упаковывает слова плотнее руновой эвристики.
	english := "The quick brown fox jumps over the lazy dog several times in a row."
	assert.Less(t, tk.Count(english), RuneTokenizer{}.Count(english))

	// Кириллица раскладывается на несколько токенов (байтовый fallback).
	assert.GreaterOrEqual(t, tk.Count("привет мир"), 2)

	// Монотонность на удлинении строки.
	base := "func main() {"
	assert.LessOrEqual(t, tk.Count(base), tk.Count(base+" fmt.Println(1) }"))
}

func TestNewTiktokenTokenizerAliasesAndModel(t *testing.T) {
	for _, name := range []string{"cl100k", TokenCl100k} {
		tk, err := NewTiktokenTokenizer(name)
		if err != nil {
			t.Skipf("cl100k_base недоступен (нет сети/кэша): %v", err)
		}
		assert.Equal(t, TokenCl100k, tk.Name())
	}

	// Имя модели LLM маппится на кодировку cl100k_base.
	tk, err := NewTiktokenTokenizer("gpt-4")
	if err != nil {
		t.Skipf("cl100k_base недоступен (нет сети/кэша): %v", err)
	}
	assert.Equal(t, "gpt-4", tk.Name())
	assert.Greater(t, tk.Count("hello world"), 0)
}

func TestTokenizerFromEnv(t *testing.T) {
	t.Run("не задана → руновая эвристика без предупреждения", func(t *testing.T) {
		t.Setenv(TokenEnvVar, "")
		tk, warn := TokenizerFromEnv()
		assert.IsType(t, RuneTokenizer{}, tk)
		assert.Empty(t, warn)
	})

	t.Run("rune → руновая эвристика", func(t *testing.T) {
		t.Setenv(TokenEnvVar, "rune")
		tk, warn := TokenizerFromEnv()
		assert.IsType(t, RuneTokenizer{}, tk)
		assert.Empty(t, warn)
	})

	t.Run("неизвестное имя → fallback с предупреждением", func(t *testing.T) {
		t.Setenv(TokenEnvVar, "no-such-encoding")
		tk, warn := TokenizerFromEnv()
		assert.IsType(t, RuneTokenizer{}, tk)
		assert.NotEmpty(t, warn)
	})

	t.Run("cl100k → точный токенизатор или offline-fallback", func(t *testing.T) {
		t.Setenv(TokenEnvVar, TokenCl100k)
		tk, warn := TokenizerFromEnv()
		if _, ok := tk.(*TiktokenTokenizer); ok {
			assert.Empty(t, warn)
		} else {
			// Словарь не скачался (офлайн) — деградация без паники.
			assert.IsType(t, RuneTokenizer{}, tk)
			assert.NotEmpty(t, warn)
		}
	})
}

func TestTiktokenTokenizerConcurrent(t *testing.T) {
	tk := newCl100k(t)

	const n = 8
	results := make([]int, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i] = tk.Count("concurrent tokenization check")
		}(i)
	}
	wg.Wait()

	for _, got := range results {
		assert.Equal(t, results[0], got)
	}
}

// --- Обрезка секций произвольным счётчиком ----------------------------------

func TestTruncatePartsWithEquivalenceWithRune(t *testing.T) {
	mk := func() []contextPart {
		return []contextPart{
			{title: "Требования", content: strings.Repeat("слово ", 40), priority: priorityRequirements},
			{title: "Код", content: strings.Repeat("fmt.Println(1)\n", 20), priority: prioritySource},
		}
	}

	want := truncateParts(mk(), 60)
	got := truncatePartsWith(estimateTokens, mk(), 60)
	assert.Equal(t, want, got)
}

func TestTruncatePartsWithUsesCounter(t *testing.T) {
	// Счётчик «руны / 2»: бюджет в его единицах вдвое щедрее,
	// поэтому обрезка должна быть мягче руновой.
	half := func(s string) int { return utf8.RuneCountInString(s) / 2 }

	mkParts := func() []contextPart {
		return []contextPart{
			{title: "Заголовок", content: strings.Repeat("слово ", 50), priority: prioritySource},
		}
	}

	halfRes := truncatePartsWith(half, mkParts(), 30)
	total := half(halfRes[0].title) + half(halfRes[0].content)
	assert.LessOrEqual(t, total, 30, "сумма по счётчику не превышает бюджет")

	runeRes := truncateParts(mkParts(), 30)
	assert.Greater(t,
		utf8.RuneCountInString(halfRes[0].content),
		utf8.RuneCountInString(runeRes[0].content),
		"щедрый счётчик сохраняет больше текста")
}

// --- Отчёт BuildForStage: метрика «использовано токенов» --------------------

// stageTokStore — минимальный contextSource для тестов отчёта этапа.
type stageTokStore struct {
	arts []*domain.Artifact
}

func (s *stageTokStore) ListByStage(_ domain.Stage) ([]*domain.Artifact, error) {
	return s.arts, nil
}

func (s *stageTokStore) Load(id string) (*domain.Artifact, error) {
	for _, a := range s.arts {
		if a.ID == id {
			return a, nil
		}
	}
	return nil, fmt.Errorf("не найден: %s", id)
}

func TestBuildForStageStoresReport(t *testing.T) {
	store := &stageTokStore{arts: []*domain.Artifact{
		{
			ID: "requirement_001", Type: domain.Requirement, Title: "Первое требование",
			Status: domain.Draft, Content: strings.Repeat("текст требования. ", 20),
		},
		{
			ID: "requirement_002", Type: domain.Requirement, Title: "Второе требование",
			Status: domain.Review, Content: strings.Repeat("другой текст. ", 15),
		},
	}}

	b := NewContextBuilder(store)
	msgs, err := b.BuildForStage(domain.StageRequirements)
	require.NoError(t, err)
	require.Len(t, msgs, 3) // system + две секции

	rep := b.LastReport()
	assert.Equal(t, DefaultMaxTokens, rep.MaxTokens)
	assert.Greater(t, rep.UsedTokens, 0)
	assert.LessOrEqual(t, rep.UsedTokens, rep.MaxTokens)
	require.Len(t, rep.Sections, 2)

	// UsedTokens — точная сумма токенов итоговых сообщений.
	tk := RuneTokenizer{}
	sum := tk.Count(msgs[0].Content)
	for _, m := range msgs[1:] {
		sum += tk.Count(m.Content)
	}
	assert.Equal(t, sum, rep.UsedTokens)

	// Прогресс-бар: доля бюджета.
	assert.InDelta(t,
		float64(rep.UsedTokens)/float64(rep.MaxTokens),
		rep.UsagePercent(), 1e-9)
}

func TestBuildForStageTruncatesToLimit(t *testing.T) {
	store := &stageTokStore{arts: []*domain.Artifact{
		{
			ID: "requirement_001", Type: domain.Requirement, Title: "Огромное требование",
			Status: domain.Draft, Content: strings.Repeat("очень много текста. ", 5000),
		},
	}}

	b := NewContextBuilder(store)
	// 400, а не 200: системный промпт с guard-инструкцией изоляции данных
	// (~290 рун при «1 руна ≈ 1 токен») сам по себе не помещается в 200 —
	// бюджет секций уходил в минус, и UsedTokens превышал лимит.
	b.SetMaxTokens(400)

	_, err := b.BuildForStage(domain.StageRequirements)
	require.NoError(t, err)

	rep := b.LastReport()
	assert.Equal(t, 400, rep.MaxTokens)
	assert.LessOrEqual(t, rep.UsedTokens, rep.MaxTokens,
		"итоговый контекст не превышает лимит")
	require.NotEmpty(t, rep.Sections)
}

func TestContextReportUsagePercentZeroMax(t *testing.T) {
	assert.Equal(t, 0.0, ContextReport{}.UsagePercent())
}
