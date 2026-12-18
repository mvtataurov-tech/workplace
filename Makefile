# Команды разработки workplace. Запуск: make <цель>.
GO ?= go
PKGS := ./internal/...

.PHONY: test test-integration test-cover test-race test-cover-modules test-ci fmt vet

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
