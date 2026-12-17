// Примеры использования LLM-клиента.
// Примеры не выполняются автоматически (нет комментария Output),
// runnable-демо находится в cmd/llmdemo.
//
// Имена соответствуют конвенции go vet: Example<Тип>_<Метод>,
// где тип и метод существуют в пакете (LLMProvider.Chat / .Stream).
package llm

import (
	"context"
	"fmt"
)

// ExampleLLMProvider_Chat — обычный запрос к LLM.
func ExampleLLMProvider_Chat() {
	config := Config{
		Endpoint: "https://api.openai.com/v1",
		APIKey:   "sk-...",
		Model:    "gpt-3.5-turbo",
	}

	client := NewLLMClient(config)

	response, err := client.Chat(context.Background(), []Message{
		{Role: "user", Content: "Привет"},
	}, ChatOptions{Model: "gpt-3.5-turbo"})
	if err != nil {
		panic(err)
	}

	fmt.Println(response.Content)
}

// ExampleLLMProvider_Stream — потоковый запрос с построчным выводом.
func ExampleLLMProvider_Stream() {
	// Конфигурация для LM Studio (локальный сервер).
	config := Config{
		Endpoint: "http://localhost:1234/v1",
		APIKey:   "lm-studio", // локальным серверам ключ не нужен, но поле обязательно
		Model:    "local-model",
	}

	client := NewLLMClient(config)

	chunks, err := client.Stream(context.Background(), []Message{
		{Role: "user", Content: "Расскажи анекдот"},
	}, ChatOptions{})
	if err != nil {
		panic(err)
	}

	// Читаем фрагменты до конца потока.
	for chunk := range chunks {
		if chunk.Err != nil {
			panic(chunk.Err)
		}
		fmt.Print(chunk.Content) // построчный вывод
		if chunk.Done {
			break
		}
	}
}
