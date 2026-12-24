package llm

import (
	"context"
	"sort"
	"time"

	"github.com/mvtataurov-tech/workplace/internal/pkg/metrics"
)

// ModelListTTL — время жизни кэша списка моделей. Список меняется редко
// (подключение новой модели к LM Studio/Ollama), а UI может запрашивать его
// при каждом открытии селектора.
const ModelListTTL = 5 * time.Minute

// ModelLister — необязательный интерфейс провайдера: список доступных моделей.
// Реализует LLMClient (кэш на ModelListTTL).
type ModelLister interface {
	ListModels(ctx context.Context) ([]string, error)
}

var _ ModelLister = (*LLMClient)(nil)

// ListModels возвращает отсортированный список ID моделей сервера.
//
// Результаты кэшируются на ModelListTTL (5 минут): каждый вызов без кэша —
// лишний HTTP-запрос к API. Ошибка не кэшируется: следующий вызов повторит
// запрос.
func (c *LLMClient) ListModels(ctx context.Context) ([]string, error) {
	if c.models != nil {
		if ids, ok := c.models.Get(""); ok {
			return ids, nil
		}
	}

	start := time.Now()
	list, err := c.client.ListModels(ctx)
	metrics.ObserveOp("llm.list_models", time.Since(start))
	if err != nil {
		metrics.IncErrors("llm.list_models", errorKind(err))
		return nil, wrapError("models", err)
	}

	ids := make([]string, 0, len(list.Models))
	for _, m := range list.Models {
		ids = append(ids, m.ID)
	}
	sort.Strings(ids)

	if c.models != nil {
		c.models.Set("", ids)
	}
	return ids, nil
}
