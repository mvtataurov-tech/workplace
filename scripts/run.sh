#!/usr/bin/env bash
# Запуск приложения workplace локально: оконный веб-интерфейс.
#
# Использование:
#   ./scripts/run.sh                                   # OpenAI (ключ из WORKPLACE_LLM_API_KEY)
#   ./scripts/run.sh -config configs/llm-studio.json   # LM Studio / Ollama
#   bash scripts/run.sh --help                         # без бита +x
#
set -euo pipefail

# Переходим в корень репозитория (скрипт лежит в scripts/).
cd "$(dirname "$0")/.."

# Зависимости: go.sum генерируется при первом запуске.
if [ ! -f go.sum ]; then
	echo "==> go mod tidy (первый запуск)"
	go mod tidy
fi

echo "==> Проверка компиляции"
go build ./...

echo "==> Запуск workplace-web (аргументы: $*)"
# exec — процесс заменяет оболочку: сигналы терминала (Ctrl+C, SIGHUP)
# и код выхода идут напрямую приложению, без прослойки bash.
exec go run ./cmd/workplace-web "$@"
