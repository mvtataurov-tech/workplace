# workplace

TUI-приложение на [Bubble Tea](https://github.com/charmbracelet/bubbletea) — рабочее место с навигацией по этапам жизненного цикла разработки и чат-панелью.

## Возможности

- **Сайдбар** со списком этапов: Epic, Requirements, Architecture, Features, Stories, Implementation, Build
- **Чат-панель** с полем ввода и историей сообщений
- Тёмная тема (тёмно-серый фон `#2b2b2b`, белый текст)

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
cmd/workplace/main.go   — точка входа
internal/ui/app.go      — корневой компонент (модель bubbletea)
internal/ui/sidebar.go  — левый сайдбар со списком этапов
internal/ui/chat.go     — правая панель для чата
internal/ui/app_test.go — тесты
```

## Запуск

```bash
go mod tidy
go run ./cmd/workplace
```

## Тесты

```bash
go test ./...
```
