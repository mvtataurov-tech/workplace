#!/usr/bin/env bash
# Прогон всех тестов проекта workplace.
#
# Использование:
#   ./scripts/test.sh          # юнит-тесты (без реального API)
#   ./scripts/test.sh -v       # с подробным выводом
#
set -euo pipefail

cd "$(dirname "$0")/.."

if [ ! -f go.sum ]; then
	echo "==> go mod tidy (первый запуск)"
	go mod tidy
fi

echo "==> go test ./... $*"
go test ./... "$@"
