package llm

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"sort"
	"strings"
	"time"
)

// ErrLimitExhausted — ответ пуст, потому что исчерпан лимит токенов
// (finish_reason=length). У моделей с рассуждениями так бывает, когда весь
// лимит уходит на «мысли» и до самого ответа дело не доходит.
var ErrLimitExhausted = errors.New("llm: ответ пуст, лимит токенов исчерпан")

func limitExhaustedError(sawReasoning bool) error {
	if sawReasoning {
		return fmt.Errorf("%w на рассуждениях модели: увеличьте «Лимит токенов ответа» (maxTokens)", ErrLimitExhausted)
	}
	return fmt.Errorf("%w: увеличьте «Лимит токенов ответа» (maxTokens)", ErrLimitExhausted)
}

// DefaultLocalTimeout — таймаут по умолчанию для локальных серверов
// (LM Studio, Ollama): загрузка модели и обработка длинного промпта на
// домашнем железе занимают заметно больше минуты.
const DefaultLocalTimeout = 5 * time.Minute

// IsLocalEndpoint сообщает, указывает ли endpoint на локальную машину или
// адрес частной сети (localhost, loopback, *.local, 10/8, 172.16/12, 192.168/16).
func IsLocalEndpoint(endpoint string) bool {
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && (ip.IsLoopback() || ip.IsPrivate())
}

// thinkTags — теги, в которые модели оборачивают рассуждения прямо в тексте ответа.
var thinkTags = []struct{ open, close string }{
	{"<think>", "</think>"},
	{"<thinking>", "</thinking>"},
}

// thinkSplitter отделяет рассуждения в тегах <think>…</think> от ответа.
// Работает с потоком: тег может прийти разрезанным между фрагментами, поэтому
// возможное начало тега в конце фрагмента придерживается до следующего.
type thinkSplitter struct {
	inThink bool
	closeTg string // закрывающий тег текущего блока
	hold    string // придержанный хвост (возможное начало тега)
	trim    bool   // срезать пробелы в начале ответа после блока рассуждений
}

// Feed обрабатывает очередной фрагмент и возвращает ответ и рассуждения из него.
func (s *thinkSplitter) Feed(text string) (content, reasoning string) {
	return s.process(s.hold+text, false)
}

// Flush выдаёт придержанный хвост в конце потока.
func (s *thinkSplitter) Flush() (content, reasoning string) {
	return s.process(s.hold, true)
}

func (s *thinkSplitter) process(text string, final bool) (content, reasoning string) {
	s.hold = ""
	var c, r strings.Builder
	emit := func(dst *strings.Builder, t string) {
		if t == "" {
			return
		}
		if dst == &c && s.trim {
			t = strings.TrimLeft(t, " \t\r\n")
			if t == "" {
				return
			}
			s.trim = false
		}
		dst.WriteString(t)
	}
	for text != "" {
		if s.inThink {
			i := strings.Index(text, s.closeTg)
			if i < 0 {
				keep := 0
				if !final {
					keep = partialSuffix(text, s.closeTg)
				}
				emit(&r, text[:len(text)-keep])
				s.hold = text[len(text)-keep:]
				break
			}
			emit(&r, text[:i])
			text = text[i+len(s.closeTg):]
			s.inThink, s.trim = false, true
			continue
		}
		// Ищем ближайший открывающий тег (и «лишний» закрывающий — его просто убираем).
		idx, tagLen, closeTg := -1, 0, ""
		for _, tg := range thinkTags {
			if i := strings.Index(text, tg.open); i >= 0 && (idx < 0 || i < idx) {
				idx, tagLen, closeTg = i, len(tg.open), tg.close
			}
			if i := strings.Index(text, tg.close); i >= 0 && (idx < 0 || i < idx) {
				idx, tagLen, closeTg = i, len(tg.close), ""
			}
		}
		if idx < 0 {
			keep := 0
			if !final {
				for _, tg := range thinkTags {
					keep = max(keep, partialSuffix(text, tg.open), partialSuffix(text, tg.close))
				}
			}
			emit(&c, text[:len(text)-keep])
			s.hold = text[len(text)-keep:]
			break
		}
		emit(&c, text[:idx])
		text = text[idx+tagLen:]
		if closeTg != "" {
			s.inThink, s.closeTg = true, closeTg
		} else {
			s.trim = true // стоящий без пары </think>: перед ним были рассуждения без открывающего тега
		}
	}
	return c.String(), r.String()
}

// partialSuffix — длина самого длинного суффикса text, который является
// собственным префиксом tag.
func partialSuffix(text, tag string) int {
	for n := min(len(tag)-1, len(text)); n > 0; n-- {
		if strings.HasSuffix(text, tag[:n]) {
			return n
		}
	}
	return 0
}

// SplitReasoning отделяет рассуждения от ответа в готовом тексте. Если есть
// только закрывающий тег (открывающий модель получила в шаблоне промпта),
// всё до него считается рассуждением.
func SplitReasoning(text string) (content, reasoning string) {
	for _, tg := range thinkTags {
		if !strings.Contains(text, tg.open) {
			if i := strings.Index(text, tg.close); i >= 0 {
				return strings.TrimLeft(text[i+len(tg.close):], " \t\r\n"), strings.TrimSpace(text[:i])
			}
		}
	}
	var s thinkSplitter
	c1, r1 := s.Feed(text)
	c2, r2 := s.Flush()
	return c1 + c2, strings.TrimSpace(r1 + r2)
}

// ModelLister — провайдер, умеющий перечислять доступные модели
// (GET /v1/models: LM Studio, Ollama, OpenAI).
type ModelLister interface {
	ListModels(ctx context.Context) ([]string, error)
}

// ListModels возвращает отсортированные идентификаторы моделей сервера.
func (c *LLMClient) ListModels(ctx context.Context) ([]string, error) {
	list, err := c.client.ListModels(ctx)
	if err != nil {
		return nil, wrapError("models", err)
	}
	ids := make([]string, 0, len(list.Models))
	for _, m := range list.Models {
		if m.ID != "" {
			ids = append(ids, m.ID)
		}
	}
	sort.Strings(ids)
	return ids, nil
}
