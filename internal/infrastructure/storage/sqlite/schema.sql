-- Схема SQLite-хранилища метаданных задач таск-трекера.
--
-- В БД живут ТОЛЬКО метаданные (id, связи, статусы, ветки) — sufficient
-- для быстрого построения дерева Epic -> Feature -> Story и фильтрации.
-- Полное описание задачи остаётся в Markdown:
--     .workplace/features/<id>.md, .workplace/stories/<id>.md

CREATE TABLE IF NOT EXISTS tasks (
    id         TEXT     PRIMARY KEY,
    type       TEXT     NOT NULL CHECK (type IN ('epic', 'feature', 'story')),
    -- Родительский узел; NULL для эпиков (корней дерева).
    parent_id  TEXT     REFERENCES tasks(id) ON DELETE CASCADE,
    title      TEXT     NOT NULL,
    status     TEXT     NOT NULL DEFAULT 'draft'
                          CHECK (status IN ('draft', 'in_progress', 'done')),
    priority   TEXT     NOT NULL DEFAULT 'medium',
    branch     TEXT,                -- git-ветка истории (feature/<id>), NULL — нет
    pr_url     TEXT,                -- ссылка на pull request, NULL — нет
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- Индекс по родителю: выборка детей узла за O(log n) при обходе дерева.
CREATE INDEX IF NOT EXISTS idx_tasks_parent_id ON tasks(parent_id);

-- Индекс по типу: ListByType('story') и т.п. без полного сканирования.
CREATE INDEX IF NOT EXISTS idx_tasks_type ON tasks(type);
