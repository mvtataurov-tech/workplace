#!/usr/bin/env bash
# Сборка и запуск десктопной версии workplace в режиме разработки.
#
# Использование:
#   ./scripts/run-desktop.sh                          # собрать и запустить
#   ./scripts/run-desktop.sh -devtools                # аргументы уходят в workplace-desktop
#   ./scripts/run-desktop.sh -width 1440 -height 900
#   bash scripts/run-desktop.sh --help                # без бита +x
#
set -euo pipefail

# Переходим в корень репозитория (скрипт лежит в scripts/).
cd "$(dirname "$0")/.."

# Зависимости: go.sum генерируется при первом запуске.
if [ ! -f go.sum ]; then
	echo "==> go mod tidy (первый запуск)"
	go mod tidy
fi

# Проверка системных зависимостей Wails v2 (CGO на Linux/macOS) —
# предупреждаем заранее, чтобы ошибка сборки не выглядела загадочной.
TAGS="production"
case "$(uname -s)" in
	Linux)
		if command -v pkg-config >/dev/null 2>&1; then
			if ! pkg-config --exists gtk+-3.0; then
				echo "==> предупреждение: gtk+-3.0 не найден (pkg-config)"
				echo "    Ubuntu/Debian: sudo apt install libgtk-3-dev libwebkit2gtk-4.1-dev"
				echo "    Fedora:        sudo dnf install gtk3-devel webkit2gtk4.1-devel gcc-c++"
			fi
			if pkg-config --exists webkit2gtk-4.0; then
				: # Debian 12 / Ubuntu 22.04 — тег не нужен
			elif pkg-config --exists webkit2gtk-4.1; then
				TAGS="$TAGS webkit2_41" # Ubuntu 24.04+
			else
				echo "==> предупреждение: webkit2gtk-4.0/4.1 не найден (pkg-config)"
				echo "    Ubuntu/Debian: sudo apt install libwebkit2gtk-4.1-dev"
				echo "    Fedora:        sudo dnf install webkit2gtk4.1-devel"
			fi
		else
			echo "==> предупреждение: pkg-config не найден — CGO-сборка может упасть"
		fi
		;;
	Darwin)
		if ! xcode-select -p >/dev/null 2>&1; then
			echo "==> предупреждение: нет Xcode Command Line Tools: xcode-select --install"
		fi
		;;
esac

echo "==> Сборка workplace-desktop (CGO_ENABLED=1, tags: $TAGS)"
mkdir -p bin
CGO_ENABLED=1 go build -trimpath -tags "$TAGS" -o bin/workplace-desktop ./cmd/workplace-desktop

echo "==> Запуск (аргументы: $*)"
# exec — процесс заменяет оболочку: сигналы терминала (Ctrl+C, SIGHUP)
# и код выхода идут напрямую приложению, без прослойки bash.
exec ./bin/workplace-desktop "$@"
