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

# --- Десктопное приложение (webview, CGO) ------------------------------------------
#
# webview_go требует CGO_ENABLED=1 и системные WebView-библиотеки каждой ОС:
#   Linux:   libgtk-3-dev + libwebkit2gtk-4.0-dev (pkg-config gtk+-3.0 webkit2gtk-4.0)
#   macOS:   Xcode Command Line Tools (WKWebView — часть системы, ничего ставить не нужно)
#   Windows: WebView2 Runtime (Win10/11); для сборки — gcc (MinGW-w64 / MSYS2 / tdm64)
#
# Особенности кросс-компиляции (CGO отключить нельзя — webview это C/C++):
#   • linux/amd64 — нативно на Linux; кросс с других ОС требует тулчейна
#     с pkg-config-файлами gtk+-3.0 и webkit2gtk-4.0 (PKG_CONFIG_PATH /
#     PKG_CONFIG_SYSROOT_DIR) — на практике редкость, собирайте на целевой ОС.
#   • darwin/arm64|amd64 — собирайте на macOS с Xcode CLT; кросс с Linux
#     возможен только через osxcross + macOS SDK (framework WebKit).
#   • windows/amd64 — кросс с Linux/macOS: CC=x86_64-w64-mingw32-gcc
#     (пакет mingw-w64); на нативной Windows CC не нужен — Go сам найдёт gcc.
#     webview_go статически линкует mswebview2, отдельная сборка не требуется.
DESKTOP_PKG := ./cmd/workplace-desktop
BIN_DIR     := bin

LINUX_ARCH   ?= amd64
MACOS_ARCH   ?= arm64           # arm64 | amd64
WINDOWS_ARCH ?= amd64
CC_WINDOWS   ?=                 # кросс с Linux/macOS: x86_64-w64-mingw32-gcc

.PHONY: build-desktop build-desktop-linux build-desktop-macos build-desktop-windows run-desktop clean-desktop

# Нативная десктопная сборка под текущую ОС — самый надёжный путь.
build-desktop:
	CGO_ENABLED=1 go build -trimpath -o $(BIN_DIR)/workplace-desktop $(DESKTOP_PKG)

# Linux. На нативном хосте CC не нужен; для кросса — тулчейн и pkg-config
# целевой системы (gtk+-3.0, webkit2gtk-4.0).
build-desktop-linux:
	CGO_ENABLED=1 GOOS=linux GOARCH=$(LINUX_ARCH) \
		go build -trimpath -ldflags="-s -w" \
		-o $(BIN_DIR)/workplace-desktop-linux-$(LINUX_ARCH) $(DESKTOP_PKG)

# macOS. Выполнять на Mac с Xcode CLT; архитектура — MACOS_ARCH=arm64|amd64.
build-desktop-macos:
	CGO_ENABLED=1 GOOS=darwin GOARCH=$(MACOS_ARCH) \
		go build -trimpath -ldflags="-s -w" \
		-o $(BIN_DIR)/workplace-desktop-darwin-$(MACOS_ARCH) $(DESKTOP_PKG)

# Windows. Нативно — gcc в PATH (CC_WINDOWS пуст); кросс с Linux/macOS:
#   make build-desktop-windows CC_WINDOWS=x86_64-w64-mingw32-gcc
build-desktop-windows:
	CGO_ENABLED=1 GOOS=windows GOARCH=$(WINDOWS_ARCH) $(if $(CC_WINDOWS),CC=$(CC_WINDOWS)) \
		go build -trimpath -ldflags="-s -w" \
		-o $(BIN_DIR)/workplace-desktop-windows-$(WINDOWS_ARCH).exe $(DESKTOP_PKG)

# Сборка + запуск под текущую ОС (режим разработки).
run-desktop:
	./scripts/run-desktop.sh

clean-desktop:
	rm -rf $(BIN_DIR)
