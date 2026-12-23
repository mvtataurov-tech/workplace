// AGENT-UI-07: уведомления о завершении сессии агента.
//
// Notifier отправляет webhook (POST JSON) при завершении сессии — для
// интеграции со Slack/Telegram через шлюзы. TUI дополнительно использует
// звуковой сигнал (BEL), веб — Notification API браузера.
package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// webhookTimeout — таймаут POST-запроса webhook.
const webhookTimeout = 10 * time.Second

// Notifier — отправитель уведомлений о завершении сессий агента.
type Notifier struct {
	WebhookURL string
	Client     *http.Client // nil → http.Client с таймаутом 10s
}

// NewNotifier создаёт notifier с webhook-адресом (пустой URL — выключен).
func NewNotifier(webhookURL string) *Notifier {
	return &Notifier{
		WebhookURL: strings.TrimSpace(webhookURL),
		Client:     &http.Client{Timeout: webhookTimeout},
	}
}

// Enabled — настроен ли notifier.
func (n *Notifier) Enabled() bool {
	return n != nil && strings.TrimSpace(n.WebhookURL) != ""
}

// webhookPayload — тело POST-запроса.
type webhookPayload struct {
	Event   string     `json:"event"`
	Session *UISession `json:"session"`
}

// Notify отправляет уведомление о завершении сессии. Ошибки сети —
// возвращаемые вызывающему (вызывающий обычно их игнорирует: агент уже
// отработал). Блокирующий вызов до webhookTimeout.
func (n *Notifier) Notify(sess *UISession) error {
	if !n.Enabled() || sess == nil {
		return nil
	}
	client := n.Client
	if client == nil {
		client = &http.Client{Timeout: webhookTimeout}
	}
	body, err := json.Marshal(webhookPayload{
		Event:   "agent_session_finished",
		Session: sess,
	})
	if err != nil {
		return fmt.Errorf("agent: сериализация webhook: %w", err)
	}
	req, err := http.NewRequest(http.MethodPost, n.WebhookURL, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("agent: запрос webhook: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("agent: отправка webhook: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("agent: webhook вернул HTTP %d", resp.StatusCode)
	}
	return nil
}
