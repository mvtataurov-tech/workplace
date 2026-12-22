# Точная токенизация (ROAD-07)

## Зачем

`ContextBuilder` укладывает артефакты проекта и исходный код в лимит токенов
контекста LLM. Изначально длина оценивалась эвристикой `RuneTokenizer`
«1 руна ≈ 1 токен». Для английского текста (код, идентификаторы, ключевые
слова) это завышение в ~3–4 раза: бюджет считался исчерпанным задолго до
реального лимита модели, секции обрезались агрессивнее необходимого, и в LLM
уходило меньше полезного кода и требований.

Точный BPE-подсчёт (алгоритм токенизации GPT-4/GPT-3.5 — `cl100k_base`)
возвращает контексту максимум полезного содержимого в рамках окна модели.

## Архитектура

```
Tokenizer (интерфейс, internal/app/context_tokens.go)
├── RuneTokenizer      — эвристика «1 руна ≈ 1 токен» (по умолчанию)
└── TiktokenTokenizer  — точный BPE поверх pkoukk/tiktoken-go v0.1.6
                          (pure Go, без CGO; cl100k_base / p50k_base)
```

- `NewTiktokenTokenizer(name)` — имя кодировки (`cl100k_base`, `p50k_base`,
  псевдонимы `cl100k`, `p50k`) или имя модели LLM (`gpt-4`,
  `text-davinci-003`). Пустое имя → `cl100k_base`.
- `Count(text)` потокобезопасен (мьютекс сериализует доступ к кодировке).
- `Name()` — имя для логов и метрик.

## Выбор токенизатора

### Программно

```go
tk, err := app.NewTiktokenTokenizer("cl100k_base")
if err != nil {
    // словарь недоступен — деградируем на эвристику
}
b := app.NewContextBuilder(store, tk)
// или позже:
b.SetTokenizer(tk) // сбрасывает кэш токенов файлов
```

### Через окружение

```go
tk, warn := app.TokenizerFromEnv() // WORKPLACE_TOKENIZER
if warn != "" {
    // показать в TUI/логах: точный токенизатор недоступен,
    // работает эвристика
}
```

| `WORKPLACE_TOKENIZER` | Результат |
|---|---|
| не задана / `rune` | `RuneTokenizer` (прежнее поведение) |
| `cl100k`, `cl100k_base` | точный BPE GPT-4/3.5 |
| `p50k`, `p50k_base` | точный BPE старых моделей кода |
| имя модели (`gpt-4`, …) | кодировка, соответствующая модели |
| неизвестное значение / офлайн без кэша | fallback на `RuneTokenizer` + предупреждение |

## Словарь BPE и офлайн-режим

`tiktoken-go` скачивает словарь при первом использовании и кэширует его в
`$TIKTOKEN_CACHE_DIR` (по умолчанию `<tmpdir>/data-gym-cache`). Для
офлайн-машин подготовьте кэш заранее:

```bash
export TIKTOKEN_CACHE_DIR=.workplace/cache/tiktoken
# файл словаря: $TIKTOKEN_CACHE_DIR/<sha1 от URL> — создаётся tiktoken-go
# при первом успешном запуске с сетью.
```

Если словарь недоступен, `TokenizerFromEnv` **не падает**, а возвращается к
эвристике с текстом предупреждения — сборка контекста продолжается как раньше.

## Кэш токенов файлов

Число токенов файлов исходного кода кэшируется (`fileTokenCache`) с
инвалидацией по отпечатку **mtime + size**: запись действительна, пока файл
не менялся; при изменении пересчитывается автоматически. Ручная инвалидация —
`ContextBuilder.InvalidateCache(path)`. `SetTokenizer` сбрасывает кэш целиком
(счётчики прежнего токенизатора недействительны).

## Метрика «использовано токенов»

`BuildForStage`, как и `BuildForStory`, сохраняет отчёт (`LastReport()`):

```go
rep := b.LastReport()
rep.MaxTokens   // лимит бюджета
rep.UsedTokens  // фактическая сумма токенов итоговых сообщений
rep.Sections    // режим каждой секции: full / truncated / omitted
pct := rep.UsagePercent() // доля бюджета (0..1) — для прогресс-бара
```

`UsedTokens` считается **фактическим** токенизатором билдера по итоговым
сообщениям (не оценкой), поэтому инвариант `UsedTokens ≤ MaxTokens`
выполняется всегда: секции, не поместившиеся из-за расхождения оценки и BPE,
помечаются `omitted`.

## Обратная совместимость

- `NewContextBuilder(store)` без токенизатора → `RuneTokenizer`, поведение
  прежнее.
- `truncateParts` / `assembleMessages` сохранены как руновые обёртки над
  `truncatePartsWith` / `assembleMessagesWith` (произвольный счётчик).
- Новый токен в `go.mod`: `pkoukk/tiktoken-go v0.1.6` (+ indirect
  `dlclark/regexp2`). CGO не требуется.

## Тесты

`internal/app/tokenizer_tiktoken_test.go`:

- точность и детерминизм подсчёта (пропуск при отсутствии сети —
  `t.Skipf`, если словарь BPE не скачался);
- плотность BPE против руновой эвристики на английском;
- фабрика: псевдонимы, имя модели, неизвестное имя → ошибка;
- `TokenizerFromEnv`: все ветки включая offline-fallback;
- конкурентный `Count` (race-detector в CI);
- `truncatePartsWith`: эквивалентность руновому пути и уважение к счётчику;
- отчёт `BuildForStage`: сумма токенов сообщений, лимит, `UsagePercent`.

## Дальше (follow-up)

- Проводка `TokenizerFromEnv()` в `internal/ui` и `cmd/workplace-web`
  (конфиг `.workplace/config.yaml`).
- Подсчёт prompt/completion токенов из ответов LLM (ROAD-06, метрики).
