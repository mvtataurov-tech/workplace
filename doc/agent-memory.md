# Система памяти AI-агента (AGENT-MEM)

Память решает проблему переполнения контекста LLM на длинных задачах и
переносит знания между сессиями. Состоит из краткосрочной памяти (в рамках
сессии), долгосрочной памяти (между сессиями), инструментов доступа и
автоматического извлечения знаний.

```
┌────────────────────────── Run(task) ──────────────────────────┐
│ buildMessages:                                                │
│   1. системный промпт            (≤ 1000 токенов)             │
│   2. «Вспомни из прошлых сессий» (≤ 2000, LongTermMemory)     │
│   3. [Контекст проекта]          (≤ 4000, ProjectContext)     │
│   4. задача                      (≤ 500)                      │
│   5. история сессии              (остаток до max_tokens)      │
│         ▲ ShortTermMemory.SummarizeIfNeeded на каждой итерации│
└──────────────┬─────────────────────────────────────────────────┘
               │ после attempt_completion (+ auto_extract)
               ▼
   LLM «Выдели ключевые факты» → LongTermMemory.Store
```

## 1. Краткосрочная память (AGENT-MEM-01)

`memory.ShortTermMemory` хранит историю сообщений текущей сессии:

```go
stm := memory.NewShortTermMemory(cfg.Memory.ShortTerm, llmClient)
stam.Add(msg)                 // зеркало каждого сообщения ReAct-цикла
stm.Get()                     // саммари (system) + сообщения
stm.SummarizeIfNeeded(ctx, 8000)
```

**Стратегия суммаризации.** На каждой итерации цикла агент вызывает
`SummarizeIfNeeded`. Если оценка токенов истории превышает
`max_tokens * summarize_threshold` (по умолчанию 80% из 8000):

1. старая часть истории (всё кроме последних `keep_last_messages`, по умолчанию 10)
   отправляется в LLM с промптом «Суммаризируй историю»;
2. предыдущее саммари (если было) включается в промпт — суммаризация инкрементальная;
3. старая часть заменяется системным сообщением `[Суммаризация истории сессии]`,
   хвост из N сообщений сохраняется без изменений;
4. результат кэшируется в `Summarizer` по SHA-256 от «предыдущее саммари +
   суммаризируемая часть» — повторный запрос для той же истории не дёргает LLM
   (важно при восстановлении сессии и повторных итерациях).

Если краткосрочная память не подключена (`AgentDeps.ShortTerm == nil`),
действует прежний байтовый `compactHistory` как fallback.

## 2. Долгосрочная память (AGENT-MEM-02)

Интерфейс:

```go
type LongTermMemory interface {
    Store(key string, content string, metadata map[string]any) error
    Search(query string, limit int) ([]MemoryEntry, error)
    Delete(key string) error
    List() ([]MemoryEntry, error)
}
```

### FileBasedMemory (type: file)

JSON-записи в `.workplace/agent-memory/` (имя файла — SHA-256 ключа).
Поиск — по токенам запроса против ключа (вес 2), контента и метаданных (вес 1);
сортировка по убыванию релевантности. При превышении `max_entries` вытесняются
самые старые записи.

### VectorMemory (type: vector)

Семантический поиск: контент эмбеддится через `HTTPEmbedder`
(OpenAI-совместимый `/v1/embeddings`: LM Studio, Ollama, vLLM) и хранится
в Qdrant (`QdrantClient`: ленивое создание коллекции, upsert/search/delete/scroll).

## 3. Инструменты памяти (AGENT-MEM-03)

| Инструмент | Аргументы | Назначение |
|---|---|---|
| `memory_store` | `key`, `content`, `tags[]?` | сохранить знание в долгосрочную память |
| `memory_search` | `query`, `limit?=5` | поиск по долгосрочной памяти |
| `memory_list` | — | все записи (недавние первыми) |
| `memory_delete` | `key` | удалить запись |
| `memory_recall` | `last?=20` | история текущей сессии (краткосрочная память) |

Риски операций: search/list/recall — `safe`, store/delete — `moderate`
(автоподтверждаются политикой по умолчанию).

Сборка: `tools.NewMemoryTools(ltm, stm)` или через `AdvancedDeps.LongTerm/ShortTerm`.

## 4. Автоматическое извлечение знаний (AGENT-MEM-04)

После успешного `attempt_completion`, если `auto_extract: true` и подключена
долгосрочная память, агент отправляет расшифровку сессии в LLM с промптом
«Выдели ключевые факты о проекте из этой сессии» и сохраняет каждый факт
под ключом `auto/{timestamp}/fact-{n}` с метаданными `source: auto_extract`
и `session_id`. Ответ парсится как построчно (`- факт`), так и JSON-массивом.
Ошибки не прерывают Run — только warning в логе.

## 5. Интеграция с контекстом (AGENT-MEM-05/07)

`Agent.buildMessages(ctx, task)` собирает стартовый контекст:

1. системный промпт — до `system_prompt_tokens` (1000);
2. релевантные знания долгосрочной памяти (`Search(task)`) блоком
   «Вспомни из прошлых сессий: …» — до `long_term_tokens` (2000),
   приоритет: недавние записи выше;
3. `[Контекст проекта]` через `AgentDeps.ProjectContext` — до 4000 токенов;
4. задача пользователя — до `task_tokens` (500);
5. история сессии — остаток бюджета `short_term.max_tokens` (8000).

## 6. Суммаризация вывода инструментов (AGENT-MEM-06)

Если вывод инструмента превышает `tool_output_summarize.threshold_tokens`
(2000) и включена суммаризация, он сжимается через LLM с промптом
«Суммаризируй этот вывод, сохранив ключевую информацию». Кэш — по хэшу
вывода (повторный одинаковый вывод не суммаризируется повторно).
**Исключения:** `file_read` и `artifact_read` — код не суммаризируется,
а только усечается до жёсткого потолка (`threshold * 4`) с маркером
`[обрезано: вывод инструмента]`. Ошибки инструментов не суммаризируются.

## Конфигурация (config.yaml)

```yaml
agent:
  memory:
    short_term:
      max_tokens: 8000          # бюджет истории сессии
      keep_last_messages: 10    # хвост без суммаризации
      summarize_threshold: 0.8  # запуск суммаризации при 80% бюджета
    long_term:
      enabled: true
      type: file                # file | vector
      path: .workplace/agent-memory/
      max_entries: 1000
      # --- только для type: vector ---
      url: http://localhost:6333        # Qdrant
      collection: workplace-agent-memory
      embed_url: http://localhost:1234/v1/embeddings
      embed_model: text-embedding-model
    auto_extract: true          # извлечение знаний после attempt_completion
    tool_output_summarize:
      enabled: true
      threshold_tokens: 2000
    # Лимиты секций контекста (необязательно, есть defaults):
    system_prompt_tokens: 1000
    long_term_tokens: 2000
    project_context_tokens: 4000
    task_tokens: 500
```

## Wire-пример

```go
ltm, _ := memory.NewFileBasedMemory(
	cfg.Memory.LongTerm.Path, cfg.Memory.LongTerm.MaxEntries)
stm := memory.NewShortTermMemory(cfg.Memory.ShortTerm, llmClient)

agent := agent.NewAgent(cfg, agent.AgentDeps{
	LLM:       llmClient,
	Registry:  reg,
	ShortTerm: stm,
	LongTerm:  ltm,
})
// Инструменты memory_* — через tools.AdvancedDeps{LongTerm: ltm, ShortTerm: stm}.
```

## Тестирование (AGENT-MEM-08)

- `memory/` — токены, Add/Get, SummarizeIfNeeded на mock LLM, кэш суммаризации,
  FileBasedMemory (store/search/delete/list/eviction), VectorMemory;
- `agent/memory_internal_test.go` — TestBuildMessages_FullContext,
  TestAutoExtractKnowledge, TestToolOutputSummarization, интеграция STM в Run;
- `tools/memory_tools_test.go` — сквозной прогон всех пяти инструментов.

```bash
go test ./internal/app/agent/... -run 'Memory|Facts|BuildMessages|ToolOutput' -v
```
