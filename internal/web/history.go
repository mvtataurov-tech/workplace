package web

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/mvtataurov-tech/workplace/internal/app"
	"github.com/mvtataurov-tech/workplace/internal/infrastructure/llm"
)

// historyVersion — версия формата файла истории.
const historyVersion = 1

// maxHistoryMessages — предел длины сохраняемой (и отправляемой в LLM)
// истории: при превышении отбрасываются самые старые сообщения.
const maxHistoryMessages = 200

type historyFile struct {
	Version  int          `json:"version"`
	Messages []messageDTO `json:"messages"`
}

// trimHistory оставляет последние maxHistoryMessages сообщений; история
// всегда начинается с вопроса пользователя.
func trimHistory(h []llm.Message) []llm.Message {
	if len(h) <= maxHistoryMessages {
		return h
	}
	h = append([]llm.Message(nil), h[len(h)-maxHistoryMessages:]...)
	for len(h) > 0 && h[0].Role != "user" {
		h = h[1:]
	}
	return h
}

// loadHistory читает историю чата. Отсутствие файла — пустая история.
// Повреждённый файл переименовывается в «*.corrupt», чтобы не затереть его
// при следующем сохранении, и работа продолжается с пустой историей.
func loadHistory(path string) []llm.Message {
	if path == "" {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("workplace-web: не удалось прочитать историю %s: %v", path, err)
		}
		return nil
	}
	var f historyFile
	if err := json.Unmarshal(data, &f); err != nil || f.Version != historyVersion {
		if err == nil {
			err = fmt.Errorf("неподдерживаемая версия формата %d", f.Version)
		}
		bad := path + ".corrupt"
		log.Printf("workplace-web: история %s не прочитана (%v), файл сохранён как %s", path, err, bad)
		_ = os.Rename(path, bad)
		return nil
	}
	msgs := make([]llm.Message, 0, len(f.Messages))
	for _, m := range f.Messages {
		if (m.Role == "user" || m.Role == "assistant") && m.Content != "" {
			msgs = append(msgs, llm.Message{Role: m.Role, Content: m.Content})
		}
	}
	return trimHistory(msgs)
}

// saveHistory атомарно записывает историю (права 0600: в переписке может
// быть что угодно). Пустая история удаляет файл.
func saveHistory(path string, h []llm.Message) error {
	if path == "" {
		return nil
	}
	if len(h) == 0 {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	f := historyFile{Version: historyVersion, Messages: make([]messageDTO, 0, len(h))}
	for _, m := range h {
		f.Messages = append(f.Messages, messageDTO{Role: m.Role, Content: m.Content})
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".history-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// persistLocked сохраняет историю и зеркалит её в состояние сессий
// (SessionManager), чтобы снапшот /api/session содержал актуальный чат.
// Вызывать под s.mu; ошибка записи не роняет чат — она пишется в лог.
func (s *Server) persistLocked() {
	s.history = trimHistory(s.history)
	if err := saveHistory(s.opts.HistoryPath, s.history); err != nil {
		log.Printf("workplace-web: не удалось сохранить историю: %v", err)
	}

	// Зеркало чата в SessionManager (история серверная — одна на workspace;
	// пер-сессийная изоляция чата — возможный шаг эволюции).
	msgs := make([]app.Message, 0, len(s.history))
	for _, m := range s.history {
		msgs = append(msgs, app.Message{Role: m.Role, Content: m.Content})
	}
	s.sessions.SetChatAll(msgs)
}
