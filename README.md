# workplace

TUI-приложение на [Bubble Tea](https://github.com/charmbracelet/bubbletea) — рабочее место с навигацией по этапам жизненного цикла разработки и чат-панелью.

## Возможности

- **Сайдбар** со списком этапов: Epic, Requirements, Architecture, Features, Stories, Implementation, Build
- **Чат-панель** с полем ввода и историей сообщений
- Тёмная тема (тёмно-серый фон `#2b2b2b`, белый текст)
- **LLM-клиент** через OpenAI-совместимый API: Chat + Stream, поддержка LM Studio и Ollama

## Управление

| Клавиша | Действие |
|---|---|
| `Tab` | Переключение фокуса между сайдбаром и чатом |
| `↑` / `↓` (или `k` / `j`) | Выбор этапа в сайдбаре |
| `Enter` | Отправка сообщения в чате |
| `Backspace` | Удаление символа во вводе |
| `Esc` / `q` / `Ctrl+C` | Выход из приложения |

## Структура проекта

```
cmd/workplace/main.go              — точка входа TUI
cmd/llmdemo/main.go                — демо LLM-клиента (потоковый вывод)
internal/ui/app.go                 — корневой компонент (модель bubbletea)
internal/ui/sidebar.go             — левый сайдбар со списком этапов
internal/ui/chat.go                — правая панель для чата
internal/infrastructure/llm/
    provider.go                    — интерфейс LLMProvider и типы
    client.go                      — клиент поверх go-openai (Chat + Stream)
    config.go                      — конфигурация (JSON-файл + env)
configs/llm-studio.example.json    — пример конфига для LM Studio
```

## Запуск TUI

```bash
go mod tidy
go run ./cmd/workplace
```

## LLM-клиент

Интерфейс `LLMProvider`:

```go
type LLMProvider interface {
	Chat(ctx context.Context, messages []Message, opts ChatOptions) (*Response, error)
	Stream(ctx context.Context, messages []Message, opts ChatOptions) (<-chan StreamChunk, error)
}
```

### Пример использования

```go
client := llm.NewLLMClient(llm.Config{
	Endpoint: "https://api.openai.com/v1",
	APIKey:   "sk-...",
	Model:    "gpt-3.5-turbo",
})

response, err := client.Chat(ctx, []llm.Message{
	{Role: "user", Content: "Привет"},
}, llm.ChatOptions{Model: "gpt-3.5-turbo"})
```

Стриминг (построчный вывод):

```go
chunks, err := client.Stream(ctx, messages, opts)
for chunk := range chunks {
	if chunk.Err != nil { /* обработка ошибки */ }
	fmt.Print(chunk.Content)
	if chunk.Done { break }
}
```

### Конфигурация

Приоритет: **переменные окружения > JSON-файл > значения по умолчанию**.

Переменные окружения: `WORKPLACE_LLM_ENDPOINT`, `WORKPLACE_LLM_API_KEY`, `WORKPLACE_LLM_MODEL`.

Пример JSON-конфига для LM Studio (`configs/llm-studio.example.json`):

```json
{
  "endpoint": "http://localhost:1234/v1",
  "apiKey": "lm-studio",
  "model": "local-model",
  "timeoutSeconds": 120
}
```

Для Ollama: `WORKPLACE_LLM_ENDPOINT=http://localhost:11434/v1`.

### Демо

```bash
# OpenAI
WORKPLACE_LLM_API_KEY=sk-... go run ./cmd/llmdemo -prompt "Привет!"

# LM Studio (конфиг из файла)
go run ./cmd/llmdemo -config configs/llm-studio.example.json
```

### Обработка ошибок

Клиент классифицирует ошибки через `errors.Is`:

- `llm.ErrTimeout` — таймаут запроса (контекст или сеть)
- `llm.ErrNetwork` — сетевая ошибка (соединение, DNS)
- Ошибки API (`invalid_api_key`, лимиты и т.п.) оборачиваются с кодом из ответа

## Тесты

```bash
go test ./...
```

Интеграционные тесты (`TestLLMClientChat`, `TestLLMClientStream`) требуют `OPENAI_API_KEY` и пропускаются без него; юнит-тесты работают на mock-сервере через `httptest`.