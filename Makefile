# Команды разработки workplace. Запуск: make <цель>.
GO ?= go
PKGS := ./internal/...

.PHONY: test test-integration test-cover test-race test-cover-modules test-ci fmt vet bench bench-storage bench-app bench-llm bench-agent

# Все юнит-тесты (без реального API; интеграционные LLM-тесты пропускаются без OPENAI_API_KEY).
test:
	$(GO) test -count=1 $(PKGS)

# Тесты с детектором гонок.
test-race:
	$(GO) test -race -count=1 $(PKGS)

# Покрытие: coverage.out (профиль), coverage.html (отчёт), итог в консоли.
# Интеграционные тесты: настоящие git, хранилище и shell, LLM — httptest.
test-integration:
	$(GO) vet -tags=integration ./tests/...
	$(GO) test -race -count=1 -tags=integration -v ./tests/integration/...

test-cover:
	$(GO) test -count=1 -coverprofile=coverage.out $(PKGS)
	$(GO) tool cover -func=coverage.out | grep total
	$(GO) tool cover -html=coverage.out -o coverage.html
	@echo "Отчёт о покрытии: coverage.html"

# Пороги покрытия по core-модулям (stage_manager, context_*, code_generator,
# file_store, markdown) и по проекту в целом. Требует coverage.out.
test-cover-modules: coverage.out
	./scripts/check_coverage.sh coverage.out

coverage.out:
	$(MAKE) test-cover

fmt:
	@test -z "$$(gofmt -l .)" || (gofmt -l . && echo "gofmt: есть неотформатированные файлы" && exit 1)

vet:
	$(GO) vet ./...

# Все проверки, как в CI: формат, vet, гонки, покрытие и пороги.
test-ci: fmt vet test-race test-cover
	./scripts/check_coverage.sh coverage.out
	@echo "Все проверки пройдены"

# --- Бенчмарки производительности -------------------------------------------------
#
# Все бенчмарки критических путей (ListByStage, ContextBuilder, TaskSync, LLM Stream).
bench:
	$(GO) test -run='^$$' -bench=. -benchmem $(PKGS)

# Только хранилище: ListByStage (индекс/наивный путь), UpdateStatuses batch.
bench-storage:
	$(GO) test -run='^$$' -bench='ListByStage|UpdateStatus' -benchmem ./internal/infrastructure/storage/

# Только прикладной слой: сборка контекста и синхронизация статусов.
bench-app:
	$(GO) test -run='^$$' -bench='ContextBuilder|TaskSync' -benchmem ./internal/app/

# Только LLM: пропускная способность стриминга (httptest SSE-сервер).
bench-llm:
	$(GO) test -run='^$$' -bench=LLMStream -benchmem ./internal/infrastructure/llm/

# Только AI-агент: ReAct-цикл, инструменты, суммаризация, сборка контекста.
bench-agent:
	$(GO) test -run='^$$' -bench=. -benchmem ./internal/app/agent/

# --- Десктопное приложение (Wails v2) ----------------------------------------------
#
# Wails v2: WebView2 на Windows (чистый Go, CGO не нужен), WKWebView на macOS
# (CGO, Xcode CLT), WebKitGTK на Linux (CGO, libgtk-3-dev + libwebkit2gtk).
#
# Linux: webkit2gtk-4.0 (Debian 12 / Ubuntu 22.04) либо webkit2gtk-4.1
# (Ubuntu 24.04+) — для 4.1 нужен тег сборки webkit2_41 (определяется ниже).
#
# Тег production отключает DevTools (F12/Ctrl+Shift+I) и проставляется явно во
# ВСЕХ целях ниже, а не полагается на дефолт wails CLI: иначе для Windows/macOS
# критерий «DevTools закрыты в релизе» держался бы на поведении инструмента.
#
# wails CLI: go install github.com/wailsapp/wails/v2/cmd/wails@v2.17.5
# Фронтенд уже встроен в internal/web и обслуживается локальным HTTP-сервером,
# поэтому npm-сборка не нужна: wails build -s (skip frontend) -skipbindings.
# В wails.json пустые frontend:install/frontend:build, поэтому -s обязателен —
# без него CLI попытается собрать фронтенд. Результат — в cmd/workplace-desktop/build/bin/.
#
# Кросс-сборка:
#   • windows/amd64 — с любой ОС без CGO (go-webview2 — чистый Go);
#   • darwin/arm64|amd64 — только на macOS с Xcode CLT (CGO + WebKit framework);
#   • linux — нативно; кросс требует тулчейн с pkg-config целевой GTK/WebKit.
DESKTOP_PKG := ./cmd/workplace-desktop
DESKTOP_DIR := cmd/workplace-desktop
BIN_DIR     := bin
WAILS       ?= wails

LINUX_ARCH   ?= amd64
MACOS_ARCH   ?= arm64           # arm64 | amd64 (универсальный: MACOS_ARCH=universal)
WINDOWS_ARCH ?= amd64

# Теги нативной сборки: production отключает DevTools; webkit2_41 — если
# в системе нет webkit2gtk-4.0 (Ubuntu 24.04+).
DESKTOP_TAGS := production $(shell pkg-config --exists webkit2gtk-4.0 2>/dev/null || echo webkit2_41)

# --- Ollama внутри десктопной сборки ------------------------------------------------
#
# Перед wails build цели ниже скачивают бинарник ollama целевой платформы с
# GitHub Releases в assets/ollama/ — ВНУТРИ Go-пакета wails-приложения, откуда
# его впекает //go:embed all:assets/ollama (cmd/workplace-desktop/ollama_bundle.go).
# wails.json менять не нужно: Wails не копирует сторонние файлы в сборку —
# носитель для бинарника это сам Go-исполняемый файл (embedded assets).
#
# На старте приложение распаковывает встроенный бинарник в
# <projectDir>/.workplace/bin/ollama(.exe), а OllamaProvisioner.EnsureBinary
# видит уже установленным и пропускает скачивание ~1 GB с GitHub
# (скачивание остаётся fallback-путём для сборок без этих целей).
#
# Версия пинится OLLAMA_VERSION (переопределение:
# make build-desktop-wails-linux OLLAMA_VERSION=0.13.5).
#
# Требования: curl; для Windows-сборки — unzip (Git Bash / MSYS2 / WSL).
#
# Источники (GitHub Releases, тег v$(OLLAMA_VERSION)):
#   linux   ollama-linux-<arch>.tgz    — внутри bin/ollama
#   darwin  ollama-darwin.tgz          — universal-сборка, внутри bin/ollama
#   windows ollama-windows-<arch>.zip  — внутри ollama.exe (переименовываем
#                                        в «ollama», чтобы embed-имя было единым)
OLLAMA_VERSION  ?= 0.12.6
OLLAMA_BASE_URL := https://github.com/ollama/ollama/releases/download/v$(OLLAMA_VERSION)
OLLAMA_DIR      := $(DESKTOP_DIR)/assets/ollama

.PHONY: build-desktop build-desktop-wails-linux build-desktop-wails-windows build-desktop-wails-macos run-desktop clean-desktop \
        ollama-linux ollama-darwin ollama-windows ollama-clean

# Linux: .tgz → bin/ollama → assets/ollama/ollama (+chmod).
# Скачивание во временный каталог: при обрыве не остаётся пол-бинарника.
ollama-linux:
	@mkdir -p $(OLLAMA_DIR)
	@tmp="$$(mktemp -d)"; \
	echo "==> Ollama $(OLLAMA_VERSION) linux/$(LINUX_ARCH)"; \
	curl -fL --retry 3 -o "$$tmp/pkg.tgz" "$(OLLAMA_BASE_URL)/ollama-linux-$(LINUX_ARCH).tgz"; \
	tar -xzf "$$tmp/pkg.tgz" -C "$$tmp" bin/ollama; \
	cp "$$tmp/bin/ollama" "$(OLLAMA_DIR)/ollama"; \
	chmod +x "$(OLLAMA_DIR)/ollama"; \
	rm -rf "$$tmp"
	@echo "==> $(OLLAMA_DIR)/ollama готов ($$(du -h '$(OLLAMA_DIR)/ollama' | cut -f1))"

# macOS: universal-архив ollama-darwin.tgz → bin/ollama (+chmod).
# (Архив universal — отдельно качать arm64/amd64 не нужно.)
ollama-darwin:
	@mkdir -p $(OLLAMA_DIR)
	@tmp="$$(mktemp -d)"; \
	echo "==> Ollama $(OLLAMA_VERSION) darwin/universal"; \
	curl -fL --retry 3 -o "$$tmp/pkg.tgz" "$(OLLAMA_BASE_URL)/ollama-darwin.tgz"; \
	tar -xzf "$$tmp/pkg.tgz" -C "$$tmp" bin/ollama; \
	cp "$$tmp/bin/ollama" "$(OLLAMA_DIR)/ollama"; \
	chmod +x "$(OLLAMA_DIR)/ollama"; \
	rm -rf "$$tmp"
	@echo "==> $(OLLAMA_DIR)/ollama готов ($$(du -h '$(OLLAMA_DIR)/ollama' | cut -f1))"

# Windows: .zip → распаковать ollama.exe, переименовать в «ollama»
# (единое имя для go:embed) и удалить архив с временным каталогом.
ollama-windows:
	@mkdir -p $(OLLAMA_DIR)
	@tmp="$$(mktemp -d)"; \
	echo "==> Ollama $(OLLAMA_VERSION) windows/$(WINDOWS_ARCH)"; \
	curl -fL --retry 3 -o "$$tmp/pkg.zip" "$(OLLAMA_BASE_URL)/ollama-windows-$(WINDOWS_ARCH).zip"; \
	unzip -q -j "$$tmp/pkg.zip" ollama.exe -d "$$tmp"; \
	mv "$$tmp/ollama.exe" "$(OLLAMA_DIR)/ollama"; \
	rm -rf "$$tmp"
	@echo "==> $(OLLAMA_DIR)/ollama готов ($$(du -h '$(OLLAMA_DIR)/ollama' | cut -f1))"

# Удалить скачанный бинарник (каталог assets/ollama с placeholder .gitkeep
# остаётся: без него //go:embed не соберётся).
ollama-clean:
	rm -f $(OLLAMA_DIR)/ollama $(OLLAMA_DIR)/ollama.exe

# Нативная релизная сборка под текущую ОС (быстрый путь, без wails CLI).
build-desktop:
	CGO_ENABLED=1 go build -trimpath -tags "$(DESKTOP_TAGS)" -ldflags="-s -w" \
		-o $(BIN_DIR)/workplace-desktop $(DESKTOP_PKG)

# Linux через wails build. На нативном хосте; для webkit2gtk-4.1 — тег webkit2_41.
# ollama-linux: бинарник движка впекается в сборку до wails build.
build-desktop-wails-linux: ollama-linux
	cd $(DESKTOP_DIR) && $(WAILS) build -platform linux/$(LINUX_ARCH) \
		-s -skipbindings -m -trimpath -tags "$(DESKTOP_TAGS)" \
		-o workplace-desktop-linux-$(LINUX_ARCH)

# Windows через wails build. Кросс с Linux/macOS не требует CGO/mingw;
# на нативной Windows — WebView2 Runtime входит в Win10/11.
# ollama-windows: .zip → ollama → go:embed.
build-desktop-wails-windows: ollama-windows
	cd $(DESKTOP_DIR) && $(WAILS) build -platform windows/$(WINDOWS_ARCH) \
		-s -skipbindings -m -trimpath -tags "production" \
		-o workplace-desktop-windows-$(WINDOWS_ARCH).exe

# macOS через wails build. Выполнять на Mac с Xcode CLT; архитектура —
# MACOS_ARCH=arm64|amd64 (универсальный бинарник: -platform darwin/universal).
# ollama-darwin: universal-архив → go:embed.
build-desktop-wails-macos: ollama-darwin
	cd $(DESKTOP_DIR) && $(WAILS) build -platform darwin/$(MACOS_ARCH) \
		-s -skipbindings -m -trimpath -tags "production" \
		-o workplace-desktop-darwin-$(MACOS_ARCH)

# Сборка + запуск под текущей ОС (режим разработки).
run-desktop:
	./scripts/run-desktop.sh

clean-desktop:
	rm -rf $(BIN_DIR) $(DESKTOP_DIR)/build/bin
	rm -f $(OLLAMA_DIR)/ollama $(OLLAMA_DIR)/ollama.exe
