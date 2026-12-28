# Changelog

Все значимые изменения проекта документируются в этом файле.
Формат основан на [Keep a Changelog](https://keepachangelog.com/ru/1.1.0/).

## [Unreleased]

### Добавлено — шифрование ключа API в `.workplace/llm.json`

- Новый пакет `internal/infrastructure/crypto`: `DeriveKey` (Argon2id:
  time=1, memory=64 MiB, threads=4, keyLen=32), `Encrypt`/`Decrypt`
  (AES-256-GCM, случайный nonce 12 байт хранится вместе с шифротекстом),
  строковые конверты `EncryptString`/`DecryptString` (`enc:v1:` +
  base64(salt || nonce || шифротекст)) и sentinel-ошибка
  `ErrDecryptionFailed`.
- `llm.SaveConfig` шифрует поле `apiKey` перед записью; `llm.LoadConfig`
  и `llm.ReadFileConfig` расшифровывают его при чтении. Файлы с открытым
  ключом читаются без изменений (обратная совместимость) и шифруются при
  следующем сохранении.
- Мастер-пароль — переменная окружения `WORKPLACE_MASTER_PASSWORD`.
  Без неё используется идентификатор машины (`/etc/machine-id`,
  `/var/lib/dbus/machine-id`) с предупреждением в логе; если недоступен
  и он — понятная ошибка вместо шифрования пустым паролем.
- `PUT /api/settings` при неверном мастер-пароле отвечает `422` с кодом
  `decryption_failed` и подсказкой; `workplace-web` при старте с
  нерасшифровываемым файлом печатает подсказку про `WORKPLACE_MASTER_PASSWORD`.
- Юнит-тесты: `crypto/crypto_test.go` (round trip, неверный ключ/пароль,
  повреждение данных), `llm/secret_test.go` (шифрование на диске,
  совместимость с открытым ключом, fallback на идентификатор машины),
  сценарий `decryption_failed` в `web/web_test.go`.

### Удалено — TUI (Bubble Tea): шаг 1 миграции на оконный режим

Приложение переводится в исключительно оконный режим на базе веб-интерфейса
(`internal/web/` + точка входа `cmd/workplace-web`).

- **Makefile**: удалена цель `test-e2e` — e2E-тесты гоняли TUI-бинарник
  `cmd/workplace` в псевдотерминале (`script(1)`).
- **scripts/run.sh**: запускает оконный веб-интерфейс `./cmd/workplace-web`
  вместо TUI `./cmd/workplace`.

Далее по плану (шаг 2): удаление точки входа `cmd/workplace/main.go`,
пакета `internal/ui/` и e2e-тестов TUI, чистка зависимостей Bubble Tea
(`bubbletea`, `lipgloss`, `termenv`) из go.mod/go.sum через `go mod tidy`.

### Добавлено — AI-агент: финальная полировка (AGENT-TEST-01…08)

#### Тесты

- **Интеграционные тесты агента** (`tests/integration/agent_test.go`, тег `integration`):
  семь сценариев ReAct-цикла на настоящих git/shell/ФС с mock LLM (httptest,
  OpenAI wire-format c `tool_calls`): создание файла, рефакторинг кода,
  исправление бага через чтение вывода команды, генерация тестов для функции,
  многошаговая задача (5+ шагов), подтверждение операции пользователем
  (approve/reject) и переполнение контекста с суммаризацией истории.
  Проверка: файлы созданы, коммиты сделаны, сессия сохранена, логи корректны.
- **E2E-тесты TUI** (`tests/e2e/agent_e2e_test.go`, тег `e2e`): реальный
  бинарник `cmd/workplace` запускается в псевдотерминале (`script(1)`),
  команды подаются с клавиатуры, LLM — фейковый сервер. Сценарии: запуск
  агента из чата, подтверждение операции (модалка), отмена `Ctrl+C`,
  просмотр истории сессий. Проверка: UI не зависает.
- **Бенчмарки** (`internal/app/agent/bench_test.go`):
  `BenchmarkAgent_SimpleTask`, `BenchmarkAgent_ComplexTask` (10 шагов),
  `BenchmarkToolExecution`, `BenchmarkMemorySummarization`,
  `BenchmarkContextBuilding`. Целевые показатели: простая задача < 30 с,
  сложная < 2 мин, инструмент < 100 мс (без shell_exec), суммаризация < 5 с.

#### Документация и примеры

- `examples/agent/basic` — программный запуск агента;
- `examples/agent/custom_tool` — собственный инструмент (`agent.Tool`);
- `examples/agent/custom_policy` — политика безопасности, подтверждение
  операций и лимит токенов сессии;
- README: секция «AI-агент» с примерами команд чата;
- `doc/requirements.md`: секция «AI-агент» с ID AGENT-* (включая AGENT-TEST-*);
- `configs/config.example.yaml`: секция `agent` (model, max_iterations,
  security); `configs/workplace.example.env`: блок переменных агента;
- Makefile: цели `test-e2e` и `bench-agent`.

### Миграция

Breaking changes нет — агент **opt-in**: включается командой чата `agent`
или программно через `agent.NewAgent`. Существующие конфигурации
совместимы; новые ключи секции `agent:` необязательны (применяются
значения по умолчанию).

### Известные ограничения

- Требует LLM с поддержкой **function calling** (tool use); модели без
  tool use вернут только текстовые ответы — агент завершится первой же
  итерацией без инструментов.
- Безопасность зависит от конфигурации: при пустом `security.allowed_commands`
  разрешены все shell-команды (кроме blacklist); без `Approval`-колбэка
  операции выше `auto_approve_risk` отклоняются (fail-closed).
- E2E-тесты требуют POSIX (`script(1)`); на Windows — skip.
- Суммаризация истории и извлечение знаний требуют модель, удовлетворяющую
  обычный `Chat` (есть у всех провайдеров проекта).