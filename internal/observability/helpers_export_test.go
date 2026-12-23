package observability

import (
	"context"

	"github.com/mvtataurov-tech/workplace/internal/pkg/metrics"
)

// metricsDefaultEncode — обёртка для тестов (экспозиция глобального реестра).
func metricsDefaultEncode() []byte {
	_ = context.Background()
	return metrics.Default.Encode()
}
