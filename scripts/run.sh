#!/usr/bin/env bash
# [DEPRECATED] Запуск workplace в browser-режиме: веб-сервер + браузер.
#
# Устарел с переходом на десктопный формат: основной путь запуска —
# scripts/run-desktop.sh (нативное окно через webview). Скрипт сохранён
# для headless/серверного запуска и до следующей чистки.
#
# Использование:
#   ./scripts/run.sh                                   # OpenAI (ключ из WORKPLACE_LLM_API_KEY)
#   ./scripts/run.sh -config configs/llm-studio.json   # LM Studio / Ollama
#   bash scripts/run.sh --help                         # без бита +x
#
set -euo pipefail

# Переходим в корень репозитория (скрипт лежит в scripts/).
cd "$(dirname "$0")/.."

echo "==> [deprecated] scripts/run.sh — browser-режим; рекомендуется: scripts/run-desktop.sh" >&2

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
