// Package memory реализует систему памяти AI-агента (AGENT-MEM-01…07):
//
//   - ShortTermMemory — краткосрочная память текущей сессии: история сообщений
//     для LLM с суммаризацией при переполнении контекста и кэшированием саммари;
//   - LongTermMemory — долгосрочная память между сессиями: FileBasedMemory
//     (JSON-заметки в .workplace/agent-memory/) и VectorMemory (векторное
//     хранилище Qdrant через HTTP + эмбеддинги OpenAI-совместимого API);
//   - Summarizer — суммаризация текста/истории через LLM с кэшем по хэшу;
//   - EstimateTokens / CountTokens / TruncateTokens — оценка контекста в
//     токенах без тяжёлого токенизатора.
//
// Пакет не зависит от internal/app/agent (только от internal/infrastructure/llm):
// инструменты памяти лежат в internal/app/agent/tools, интеграция с ReAct-циклом —
// в internal/app/agent.
package memory
