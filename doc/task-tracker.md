# Таск-трекер: дерево фич и историй (День 15)

> Часть документа требований проекта [workplace](../README.md).
> См. также: [requirements.md](requirements.md) · [cicd.md](cicd.md).

Дерево задач **Epic → Feature → Story** в сайдбаре, хранение в `.workplace/features/` и `.workplace/stories/`,
автоматическая feature-ветка для каждой истории и синхронизация статусов с pull request'ами.

## Требования

| ID | Требование |
|----|------------|
| TT-01 | Модели `domain.Feature`, `domain.Story`, `TaskStatus` (`draft` / `in_progress` / `done`), `Priority`; `TaskTree` и `BuildTaskTree` (сортировка по ID, «сироты» возвращаются отдельно) |
| TT-02 | Хранение: `.workplace/features/<id>.md`, `.workplace/stories/<id>.md`; YAML front-matter: `id`, `type`, `title`, `parent_id`, `status`, `priority` (+ `branch`, `pr` у историй) |
| TT-03 | Статус фичи выводится из историй (все `done` → `done`; есть работа → `in_progress`), статус эпика — из фич |
| TT-04 | `TaskService.CreateStory`: проверка родительской фичи → создание ветки `feature/<id>` → возврат на прежнюю ветку → сохранение истории с полем `branch` |
| TT-05 | `TaskService.SyncStatuses`: PR ветки `MERGED` → `done`; `OPEN` → `in_progress` (только из `draft`); `CLOSED` и «PR нет» статус не меняют; ошибка одной истории не прерывает проход |
| TT-06 | Сворачиваемое дерево в сайдбаре: `↑`/`↓` — выбор, `←` — свернуть (на листе — к родителю), `→` — развернуть (на развёрнутой — к первому ребёнку), `Enter` — выбор задачи (детали в чат) |
| TT-07 | Цвета статусов: draft — серый `○`, in_progress — жёлтый `◐`, done — зелёный `●` |
| TT-08 | Фокус на дерево — клавиша `t` на сайдбаре; `r` — синхронизация с Git; `Esc` / `t` — назад |
| TT-09 | Chat-команды: `feature <id> <название>`, `story <id> <feature_id> <название>`, `status <story_id> <статус>`, `sync` |

## Пример файлов

```text
.workplace/
  features/feature_auth.md   # parent_id: epic_001
  stories/story_login.md     # parent_id: feature_auth, status: in_progress, branch: feature/story_login
```

```markdown
---
id: story_login
type: story
title: Форма входа
parent_id: feature_auth
status: in_progress
priority: medium
branch: feature/story_login
---
```

## Архитектура

```text
internal/domain/task.go                  — Feature, Story, TaskStatus, TaskTree
internal/app/task_service.go             — TaskService (узкие интерфейсы taskStorer / taskGit)
internal/infrastructure/storage/task_store.go — TaskStore (features/, stories/)
internal/infrastructure/git/manager.go   — PullRequestState (gh pr view --json state)
internal/ui/task_tracker.go              — TaskTracker: дерево, курсор, цвета
internal/ui/task_commands.go             — интеграция в App: фокус, команды, sync
```

## Примечания

- Константы типов артефактов переименованы в `domain.ArtifactFeature` / `domain.ArtifactStory`, чтобы имена
  `domain.Feature` и `domain.Story` принадлежали моделям таск-трекера.
- Синхронизация запускается вручную (`r` в дереве или `sync` в чате) и выполняется в фоне; требуется `gh`.
- **Синхронизация статусов конкурентная:** состояния PR запрашиваются параллельно через
  `errgroup` с лимитом одновременных запросов `syncParallelism = 8` (`gh pr view` — независимый внешний
  процесс на каждую ветку; последовательный цикл из 20+ веток давал бы заметную задержку TUI).
  Результаты применяются последовательно в порядке историй, поэтому порядок изменённых ID и
  объединённых ошибок детерминирован — как при полностью последовательной реализации.
- Файлы задач сами не коммитятся — это делает пользователь вместе с остальными изменениями.
