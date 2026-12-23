# workplace

TUI-приложение на [Bubble Tea](https://github.com/charmbracelet/bubbletea) — рабочее место с навигацией по этапам жизненного цикла разработки, чат-панелью с LLM, хранилищем артефактов, git-менеджером, генерацией кода по историям, shell runner для сборки, **генерацией CI/CD workflow** и **AI-агентом** с инструментами.

> 📋 **Полный перечень требований:** [doc/requirements.md](doc/requirements.md) · [doc/shell-runner.md](doc/shell-runner.md) · [doc/cicd.md](doc/cicd.md) · [doc/task-tracker.md](doc/task-tracker.md) · [doc/ui.md](doc/ui.md) · [doc/agent.md](doc/agent.md)

## Возможности

- **Сайдбар** со списком этапов: Epic → Requirements → Architecture → Features → Stories → Implementation → Build — с иконками статусов (○ draft, ◑ review, ✓ approved)
- **Чат-панель** с полем ввода, историей сообщений и стриминговым ответом LLM
- Тёмная тема (`#2b2b2b` / белый текст)
- **Любая раскладка ввода**: длина символа проверяется в рунах (UTF-8), поэтому русские команды («утверждаю», «собрать», «справка») и обычный ввод работают из коробки
- **LLM-клиент**: OpenAI-совместимый API (OpenAI, LM Studio, Ollama), Chat + Stream, рассуждения моделей (`reasoning_content`, `</think><think>...</think>

Продолжаю — пушу финальную партию файлов: исправленный пример `custom_policy.go`, обновлённые README.md и doc/requirements.md. Отправлю их отдельно, чтобы не упереться в размер ответа:
<|end|>

<function_calls>
<invoke name=