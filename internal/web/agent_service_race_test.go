package web

import (
	"sync"
	"testing"

	"github.com/mvtataurov-tech/workplace/internal/app/agent"
)

// TestWebAgentSession_EmitConcurrentUnsubscribe — отписка SSE-клиента
// (закрытие канала) не должна паниковать параллельный emit отправкой
// в закрытый канал.
func TestWebAgentSession_EmitConcurrentUnsubscribe(t *testing.T) {
	s := newWebAgentSession("id", "task")
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			s.emit(AgentStreamEvent{Type: AgentEventThought, Data: i})
		}
	}()
	for i := 0; i < 5000; i++ {
		_, unsub := s.subscribe()
		unsub()
	}
	close(stop)
	wg.Wait()
}

// TestWebAgentSession_FinishConcurrentSnapshot — finish не должен писать
// счётчики сессии вне мьютекса: параллельный snapshot читает их под блокировкой.
func TestWebAgentSession_FinishConcurrentSnapshot(t *testing.T) {
	s := newWebAgentSession("id", "task")
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				_ = s.snapshot()
			}
		}()
	}
	s.finish(&agent.AgentResult{Iterations: 3, TotalTokens: 7}, nil, nil, nil)
	close(stop)
	wg.Wait()
}
