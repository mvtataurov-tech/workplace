#!/usr/bin/env bash
# Запуск веб-версии workplace (http://127.0.0.1:8080).
#
# Использование:
#   ./scripts/run-web.sh                              # настройки из .workplace/llm.json
#   ./scripts/run-web.sh -addr 127.0.0.1:9000
#   ./scripts/run-web.sh -config configs/llm-studio.example.json
set -euo pipefail
cd "$(dirname "$0")/.."
echo "==> Проверка компиляции"
go build ./...
echo "==> Запуск веб-версии (аргументы: $*)"
exec go run ./cmd/workplace-web "$@"
