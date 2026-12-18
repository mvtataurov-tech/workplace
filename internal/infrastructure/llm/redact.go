package llm

import (
	"regexp"
)

// --- Маскирование чувствительных данных (Redaction) -------------------------
//
// Ошибки сервера, URL запросов и тексты конфигурации могут содержать API-ключи,
// Bearer-токены и пароли в URL. До записи Event в журнал (llm.log), глобальный
// обработчик и TUI все текстовые поля маскируются RedactSecrets.

var (
	// openAIKeyRe — OpenAI-совместимый API-ключ: «sk-» + 40+ символов.
	openAIKeyRe = regexp.MustCompile(`sk-[A-Za-z0-9]{40,}`)

	// bearerTokenRe — Bearer-токен в заголовке Authorization или тексте ошибки.
	bearerTokenRe = regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/\-=]+`)

	// urlCredsRe — логин:пароль в URL (scheme://user:pass@host).
	urlCredsRe = regexp.MustCompile(`://[^:/@\s]+:[^@\s]+@`)
)

// RedactSecrets маскирует чувствительные данные в строке:
//
//   - API-ключи OpenAI (sk-…)            → sk-***;
//   - Bearer-токены                      → Bearer ***;
//   - пароли в URL (://user:pass@host)   → ://***:***@host.
//
// Финальным слоем применяется secretRe (см. retry.go) как catch-all для прочих
// форматов токенов и секретов (ghp_…, github_pat_…, AKIA…, xox*-, api_key=…).
// Порядок важен: Bearer и URL-креды, затем sk-ключи, затем catch-all; специфичные замены выполняются первыми, чтобы catch-all не
// съел уже замаскированные конструкции.
func RedactSecrets(s string) string {
	// Bearer и URL-креды первыми: токен может начинаться с «sk-», и замена
	// sk-*** до Bearer оставляла хвост «Bearer ******».
	s = bearerTokenRe.ReplaceAllString(s, "Bearer ***")
	s = urlCredsRe.ReplaceAllString(s, "://***:***@")
	s = openAIKeyRe.ReplaceAllString(s, "sk-***")
	return secretRe.ReplaceAllString(s, "***")
}

// redactedError — ошибка с замаскированным сообщением, сохраняющая цепочку:
// errors.Is/errors.As проходят сквозь Unwrap к исходной ошибке.
type redactedError struct{ err error }

func (r redactedError) Error() string { return RedactSecrets(r.err.Error()) }
func (r redactedError) Unwrap() error { return r.err }

// Redacted возвращает копию события с замаскированными текстовыми полями
// и ошибкой: Op, Model, NextModel и сообщение Err. Цепочка ошибок
// (errors.Is/As) сохраняется через redactedError.Unwrap.
func (e Event) Redacted() Event {
	e.Op = RedactSecrets(e.Op)
	e.Model = RedactSecrets(e.Model)
	e.NextModel = RedactSecrets(e.NextModel)
	if e.Err != nil {
		e.Err = redactedError{err: e.Err}
	}
	return e
}
