package observability

import (
	"github.com/mvtataurov-tech/workplace/internal/pkg/metrics"
)

// metricsDefaultEncode — обёртка для тестов (экспозиция глобального реестра).
func metricsDefaultEncode() []byte {
	return metrics.Default.Encode()
}
