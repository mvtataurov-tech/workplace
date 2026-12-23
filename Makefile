# Команды разработки workplace. Запуск: make <цель>.
GO ?= go
PKGS := ./internal/...

.PHONY: test test-integration test-e2e test-cover test-race test-cover-modules test-ci fmt vet bench bench-storage bench-app bench-llm bench-agent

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

# E2E-тесты AI-агента в реальном TUI (тег e2e): бинарник запускается
# в псевдотерминале script(1); требуются go, git и POSIX.
test-e2e:
	$(GO) vet -tags=e2e ./tests/e2e/...
	$(GO) test -count=1 -tags=e2e -v -timeout 10m ./tests/e2e/...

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
