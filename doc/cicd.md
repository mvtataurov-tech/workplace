# CI/CD генерация и финальная полировка (v1.5, День 13–14)

> Часть документа требований проекта [workplace](../README.md).
> Общие требования: [requirements.md](requirements.md) · Shell Runner: [shell-runner.md](shell-runner.md).

Генерация GitHub Actions workflow из TUI (диалог с пользователем),
help-команды и финальная полировка UI.

---

## Требования

| ID | Требование |
|----|------------|
| CD-01 | `CICDGenerator.Generate(cfg, commit)` рендерит YAML workflow, пишет `.github/workflows/ci.yml` в проект (создавая директории) и при `commit=true` делает git-коммит «ci: add GitHub Actions workflow» |
| CD-02 | Структура workflow: `name` → `on:` (триггеры) → `jobs.build` (`runs-on: ubuntu-latest`) с `actions/checkout@v4`, опциональным `setup-go` и пользовательскими шагами |
| CD-03 | `DefaultCIConfig()` — стандартный Go CI: push, setup-go 1.21, шаги Build (`go build ./...`) и Test (`go test ./...`) |
| CD-04 | YAML-эмиттер без внешних зависимостей: кавычки только когда нужны (спецсимволы `:#{}[]&*!|>'"%@\`,`; одинарные кавычки с удвоением `'` → `''`) |
| CD-05 | `ParseCISteps(input)` — разбор диалогового ввода: шаги через `;` или перевод строки, формат `[имя:] команда`; имя по двоеточию без пробелов до него; пустое имя → «Step N» |
| CD-06 | Диалог в TUI: chat-команда **`ci`** → приглашение «введите шаги через ;»; следующий ввод становится шагами; пустой ввод — `DefaultCIConfig`; **Esc** — отмена диалога |
| CD-07 | Немедленная генерация: **`ci Build: go build ./... ; Test: go test ./...`** — без диалога, сразу файл + коммит |
| CD-08 | Результат показывается в чате: «✓ CI сгенерирован: .github/workflows/ci.yml (N шагов) + git-коммит» или «⚠ Ошибка генерации CI: …» |

### Help и полировка UI

| ID | Требование |
|----|------------|
| CD-09 | Справка: клавиша **`h`** (на сайдбаре) и chat-команды **`help` / `:help` / `?` / `справка`** — список управления и команд в чате |
| CD-10 | Edge cases: лимит ввода 1024 руны; `ClearInput()` после обработки команды (команда не остаётся в поле); Esc отменяет диалог CI; панель сборки с пустым выводом показывает подсказку; клампы ширины/высоты панелей |
| CD-11 | Конфигурация окружения: `WORKPLACE_LLM_*` + `WORKPLACE_BUILD_CMD`; пример — [configs/workplace.example.env](../configs/workplace.example.env) |
| CD-12 | Сквозной интеграционный тест `TestFullWorkflow`: Epic → утверждение → Requirements → Architecture → Features → Story → генерация кода (mock LLM) → сборка (реальный Shell Runner) → CI workflow; проверка журнала git-коммитов и статусов |

---

## Пример сгенерированного workflow

```yaml
# Сгенерировано workplace TUI (команда «ci»).
name: CI
on:
  - push
jobs:
  build:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - name: Setup Go
        uses: actions/setup-go@v5
        with:
          go-version: '1.21'
      - name: Build
        run: go build ./...
      - name: Test
        run: go test ./...
```

---

## Диалог в TUI

```
Вы:  ci
AI:  CI/CD: введите шаги через «;» в формате [имя:] команда.
     Пустой ввод — стандартный Go CI (build + test). Esc — отмена.
Вы:  Lint: golangci-lint run ; Test: go test ./...
AI:  ✓ CI сгенерирован: .github/workflows/ci.yml (2 шагов) + git-коммит
```

```go
// Программное использование.
generator := app.NewCICDGenerator(gitManager)
generator.SetOutputDir(".")

path, err := generator.Generate(app.DefaultCIConfig(), true)
// → .github/workflows/ci.yml + коммит «ci: add GitHub Actions workflow»

// Свои шаги из произвольного ввода:
cfg := app.DefaultCIConfig()
cfg.Steps = app.ParseCISteps("Deploy: make deploy")
```

---

## Сквозной сценарий (TestFullWorkflow)

```text
1.  Epic          → save + «утверждаю»   (коммит «Approve epic»)
2.  Requirements  → save + утверждение
3.  Architecture  → save + утверждение
4.  Features      → проходное утверждение (этапы нельзя пропустить)
5.  Story         → save story_001
6.  Код           → CodeGenerator: mock LLM → main.go → коммит
7.  Сборка        → Shell Runner.Run("echo built") — реальный sh
8.  CI            → CICDGenerator → ci.yml + коммит
9.  Проверки      → файлы на диске, журнал коммитов, статусы этапов
```

---

## Критерии успеха (итог проекта)

- [x] GitHub Actions генерируется (диалог `ci` и команда `ci <шаги>`)
- [x] Все этапы работают end-to-end (`TestFullWorkflow`)
- [x] Документация полная (README + doc/requirements.md, shell-runner.md, cicd.md)
- [x] Нет критических багов (лимиты ввода, отмена диалога, ClearInput, клампы View)
- [x] Документация в doc/ обновлена
- [x] Скрипты запуска готовы (`scripts/run.sh`, `scripts/test.sh`)
