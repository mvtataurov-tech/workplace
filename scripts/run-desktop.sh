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

# Проверка системных зависимостей webview_go (CGO) — предупреждаем заранее,
# чтобы ошибка сборки не выглядела загадочной.
case "$(uname -s)" in
	Linux)
		if command -v pkg-config >/dev/null 2>&1; then
			for pkg in gtk+-3.0 webkit2gtk-4.0; do
				if ! pkg-config --exists "$pkg"; then
					echo "==> предупреждение: $pkg не найден (pkg-config)"
					echo "    Ubuntu/Debian: sudo apt install libgtk-3-dev libwebkit2gtk-4.0-dev"
					echo "    Fedora:        sudo dnf install gtk3-devel webkit2gtk4.0-devel gcc-c++"
				fi
			done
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

echo "==> Сборка workplace-desktop (CGO_ENABLED=1)"
mkdir -p bin
CGO_ENABLED=1 go build -trimpath -o bin/workplace-desktop ./cmd/workplace-desktop

echo "==> Запуск (аргументы: $*)"
# exec — процесс заменяет оболочку: сигналы терминала (Ctrl+C, SIGHUP)
# и код выхода идут напрямую приложению, без прослойки bash.
exec ./bin/workplace-desktop "$@"
