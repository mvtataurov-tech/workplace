# Примеры использования AI-агента

Каждый пример — отдельная программа (`package main`) в своём каталоге;
нужен OpenAI-совместимый LLM с поддержкой **function calling**
(OpenAI, LM Studio, Ollama с инструментами).

| Пример | Что показывает |
|---|---|
| [`basic/basic_usage.go`](basic/basic_usage.go) | Программный запуск агента: клиент LLM → реестр инструментов → `Agent.Run` → итог и журнал шагов |
| [`custom_tool/custom_tool.go`](custom_tool/custom_tool.go) | Собственный инструмент (`upper_case`): контракт `agent.Tool`, регистрация в общем реестре, колбэки UI |
| [`custom_policy/custom_policy.go`](custom_policy/custom_policy.go) | Политика безопасности: whitelist/blacklist команд, блокировка путей, лимит токенов, интерактивное подтверждение операций |

## Запуск

```bash
# LM Studio / Ollama (локально):
export WORKPLACE_LLM_ENDPOINT=http://localhost:1234/v1
export WORKPLACE_LLM_API_KEY=lm-studio
export WORKPLACE_LLM_MODEL=qwen2.5-coder

go run ./examples/agent/basic "Создай файл hello.txt с текстом Hello!"
go run ./examples/agent/custom_tool
go run ./examples/agent/custom_policy "Выполни git status"
```

Без `WORKPLACE_LLM_*` примеры используют дефолты (`localhost:1234/v1`,
модель `qwen2.5-coder`).

## Примеры команд чата (TUI/веб)

```
agent Создай функцию сортировки массива
agent Исправь баг в internal/app/stage_manager.go
agent Напиши тесты для CodeGenerator
agent Рефактори ContextBuilder, вынеси токенизатор
agent history            # последние 10 сессий
agent resume <id>        # повторить задачу сохранённой сессии
```
