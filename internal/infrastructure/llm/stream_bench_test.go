package llm

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

// BenchmarkLLMStream — пропускная способность стриминга: httptest-сервер
// эмулирует OpenAI-совместимый SSE-поток из chunks чанков. Измеряет полный
// путь клиента: HTTP/1.1, парсинг SSE, pumpStream, доставку в канал.
func BenchmarkLLMStream(b *testing.B) {
	const (
		chunks    = 200
		chunkText = "слово " // ~6 байт UTF-8 на чанк
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, ok := w.(http.Flusher)
		if !ok {
			return
		}
		for i := 0; i < chunks; i++ {
			fmt.Fprintf(w,
				"data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"created\":1,"+
					"\"model\":\"bench-model\",\"choices\":[{\"index\":0,\"delta\":{\"content\":%q}}]}\n\n",
				chunkText)
			flusher.Flush()
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	client := NewLLMClient(Config{Endpoint: srv.URL, APIKey: "bench", Model: "bench-model"})
	ctx := context.Background()
	msgs := []Message{{Role: "user", Content: "привет"}}

	var lastBytes int
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ch, err := client.Stream(ctx, msgs, ChatOptions{NoCache: true})
		if err != nil {
			b.Fatal(err)
		}
		lastBytes = 0
		for chunk := range ch {
			if chunk.Err != nil {
				b.Fatalf("stream: %v", chunk.Err)
			}
			lastBytes += len(chunk.Content)
			if chunk.Done {
				break
			}
		}
	}
	b.StopTimer()
	b.SetBytes(int64(lastBytes))
	b.Logf("чанков на ответ: %d, байт контента: %d", chunks, lastBytes)
}
