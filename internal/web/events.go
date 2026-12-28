// SSE-hub push-событий: смена этапов, обновления задач и строки сборки
// транслируются всем подписчикам (вкладки браузера, TUI-клиенты) через
// GET /api/events. Подписчик получает собственный буферизованный канал;
// медленный клиент пропускает события вместо блокировки publisher'а.
package web

import (
	"sync"
)

// eventBufferSize — глубина очереди подписчика. При переполнении событие
// отбрасывается (drop): состояние всегда можно перечитать через REST.
const eventBufferSize = 256

// Event — push-событие для клиентов.
type Event struct {
	Type      string `json:"type"`                 // stage_changed / task_updated / tasks_synced / build_*
	SessionID string `json:"session_id,omitempty"` // пусто — для всех сессий
	Data      any    `json:"data,omitempty"`
}

type hubSub struct {
	ch     chan Event
	filter func(Event) bool // nil — принимать всё
}

// Hub — рассылка событий подписчикам.
type Hub struct {
	mu   sync.Mutex
	next uint64
	subs map[uint64]*hubSub
}

// NewHub создаёт hub.
func NewHub() *Hub {
	return &Hub{subs: make(map[uint64]*hubSub)}
}

// Subscribe регистрирует подписчика; второй результат — функция отписки
// (идемпотентна). filter может быть nil.
func (h *Hub) Subscribe(filter func(Event) bool) (<-chan Event, func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.next++
	sub := &hubSub{ch: make(chan Event, eventBufferSize), filter: filter}
	id := h.next
	h.subs[id] = sub
	return sub.ch, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if s, ok := h.subs[id]; ok {
			delete(h.subs, id)
			close(s.ch)
		}
	}
}

// Publish рассылает событие всем подходящим подписчикам без блокировки:
// переполненный канал пропускает событие.
func (h *Hub) Publish(ev Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, sub := range h.subs {
		if sub.filter != nil && !sub.filter(ev) {
			continue
		}
		select {
		case sub.ch <- ev:
		default: // медленный клиент — пропускаем событие
		}
	}
}

// Subscribers — число активных подписчиков (для тестов и диагностики).
func (h *Hub) Subscribers() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs)
}
