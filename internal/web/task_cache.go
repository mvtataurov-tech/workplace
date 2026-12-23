// Кэш дерева задач в памяти: GET /api/tasks/tree отдаёт его без обращения
// к хранилищу; инвалидация — при любом изменении (создание задачи, смена
// статуса, синхронизация, webhook). Загрузка под RWMutex-проверкой: промах
// loaders'ом может быть обслужен дважды — это допустимо (результат одинаковый).
package web

import (
	"sync"

	"github.com/mvtataurov-tech/workplace/internal/domain"
)

type treeCache struct {
	mu    sync.RWMutex
	tree  *domain.TaskTree
	valid bool
}

func newTreeCache() *treeCache { return &treeCache{} }

// GetOrLoad возвращает закэшированное дерево; при промахе — загружает его
// через loader и сохраняет.
func (c *treeCache) GetOrLoad(loader func() (*domain.TaskTree, error)) (*domain.TaskTree, error) {
	c.mu.RLock()
	if c.valid {
		t := c.tree
		c.mu.RUnlock()
		return t, nil
	}
	c.mu.RUnlock()

	tree, err := loader()
	if err != nil {
		return nil, err // промах при ошибке — кэш остаётся невалидным
	}
	c.mu.Lock()
	c.tree, c.valid = tree, true
	c.mu.Unlock()
	return tree, nil
}

// Invalidate помечает кэш устаревшим: следующее GetOrLoad перечитает дерево.
func (c *treeCache) Invalidate() {
	c.mu.Lock()
	c.valid = false
	c.mu.Unlock()
}
