package llm

import (
	"net/http"
	"time"
)

// DefaultTransport — настроенный HTTP-транспорт по умолчанию (копия
// http.DefaultTransport с пулом соединений).
//
// Зачем: http.DefaultTransport имеет MaxIdleConnsPerHost = 2, а workplace
// держит параллельно chat/stream/список моделей к одному и тому же хосту —
// лишние соединения закрывались и открывались заново (новый TCP + TLS
// handshake на каждый запрос, ~50–150 мс на каждый). Явный пул убирает
// этот расход.
func DefaultTransport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.MaxIdleConns = 100          // общий пул idle-соединений
	t.MaxIdleConnsPerHost = 32    // на хост: chat + stream + модели + ретраи
	t.IdleConnTimeout = 90 * time.Second
	t.TLSHandshakeTimeout = 10 * time.Second
	t.ExpectContinueTimeout = time.Second
	return t
}
