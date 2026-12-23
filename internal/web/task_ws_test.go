// Integration-тесты WebSocket /ws/tasks: handshake, начальный snapshot и
// live-обновления с debounce. Клиент — минимальная реализация RFC 6455 поверх
// net.Conn (серверные кадры идут без маски), внешние зависимости не нужны.
package web

import (
	"bufio"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/mvtataurov-tech/workplace/internal/app"
	"github.com/mvtataurov-tech/workplace/internal/domain"
)

type wsTestClient struct {
	conn net.Conn
	rd   *bufio.Reader
}

// dialTasksWS — handshake и подключение к /ws/tasks (query — опционально).
func dialTasksWS(t *testing.T, ts *httptest.Server, query string) *wsTestClient {
	t.Helper()
	u, err := url.Parse(ts.URL)
	if err != nil {
		t.Fatalf("url: %v", err)
	}
	conn, err := net.Dial("tcp", u.Host)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	var keyb [16]byte
	_, _ = rand.Read(keyb[:])
	key := base64.StdEncoding.EncodeToString(keyb[:])
	req, _ := http.NewRequest("GET", ts.URL+"/ws/tasks"+query, nil)
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Sec-WebSocket-Key", key)
	req.Header.Set("Sec-WebSocket-Version", "13")
	req.Header.Set("X-Session-Token", apiTestToken)
	if err := req.Write(conn); err != nil {
		t.Fatalf("write handshake: %v", err)
	}

	rd := bufio.NewReader(conn)
	resp, err := http.ReadResponse(rd, req)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusSwitchingProtocols {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("handshake: status %d: %s", resp.StatusCode, body)
	}
	return &wsTestClient{conn: conn, rd: rd}
}

// readMessage читает один текстовый кадр и разбирает JSON.
func (c *wsTestClient) readMessage(t *testing.T) map[string]any {
	t.Helper()
	_ = c.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var hdr [2]byte
	if _, err := io.ReadFull(c.rd, hdr[:]); err != nil {
		t.Fatalf("ws: заголовок кадра: %v", err)
	}
	if op := hdr[0] & 0x0F; op != 0x1 {
		t.Fatalf("ws: opcode %#x, want text", op)
	}
	length := uint64(hdr[1] & 0x7F)
	switch length {
	case 126:
		var b [2]byte
		if _, err := io.ReadFull(c.rd, b[:]); err != nil {
			t.Fatalf("ws: длина 16 бит: %v", err)
		}
		length = uint64(binary.BigEndian.Uint16(b[:]))
	case 127:
		var b [8]byte
		if _, err := io.ReadFull(c.rd, b[:]); err != nil {
			t.Fatalf("ws: длина 64 бит: %v", err)
		}
		length = binary.BigEndian.Uint64(b[:])
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(c.rd, payload); err != nil {
		t.Fatalf("ws: тело кадра: %v", err)
	}
	var msg map[string]any
	if err := json.Unmarshal(payload, &msg); err != nil {
		t.Fatalf("ws: json: %v (payload=%q)", err, payload)
	}
	return msg
}

func newWSTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	store := &apiFakeTaskStore{}
	git := &apiFakeTaskGit{prStates: map[string]string{}}
	tsvc := app.NewTaskService(store, git)
	if err := tsvc.CreateFeature(&domain.Feature{ID: "feature_auth", Title: "Авторизация"}); err != nil {
		t.Fatalf("create feature: %v", err)
	}
	if err := tsvc.CreateStory(&domain.Story{ID: "story_login", ParentID: "feature_auth", Title: "Вход"}); err != nil {
		t.Fatalf("create story: %v", err)
	}
	ts := newAPITestServer(t, Options{Tasks: tsvc})
	return ts
}

func TestTasksWSSnapshotAndLiveUpdate(t *testing.T) {
	ts := newWSTestServer(t)
	defer ts.Close()

	c := dialTasksWS(t, ts, "")
	defer c.conn.Close()

	// Snapshot приходит первым (подписка уже активна — snapshot шлётся после Subscribe).
	msg := c.readMessage(t)
	if msg["type"] != "snapshot" {
		t.Fatalf("первое сообщение: %v, want snapshot", msg["type"])
	}
	data, _ := msg["data"].(map[string]any)
	feats, _ := data["Features"].([]any)
	if len(feats) != 1 {
		t.Fatalf("snapshot: фичи %+v", data)
	}

	// Live-обновление: создание истории → батч с task_created (debounce ≤ 1 c,
	// дедлайн чтения 5 c).
	resp, body := apiDo(t, ts, "POST", "/api/tasks/story", map[string]any{
		"id": "story_ws", "parent_id": "feature_auth", "title": "WS-история",
	}, apiToken())
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("создание истории: status %d: %s", resp.StatusCode, body)
	}

	msg = c.readMessage(t)
	if msg["type"] != "batch" {
		t.Fatalf("второе сообщение: %v, want batch", msg["type"])
	}
	events, _ := msg["events"].([]any)
	if len(events) == 0 {
		t.Fatal("batch без событий")
	}
	ev, _ := events[0].(map[string]any)
	if ev["type"] != "task_created" {
		t.Fatalf("событие: %v, want task_created", ev["type"])
	}
	ed, _ := ev["data"].(map[string]any)
	if ed["id"] != "story_ws" || ed["kind"] != "story" {
		t.Fatalf("данные события: %+v", ed)
	}
	// Инкрементальность: в событии достаточно данных для вставки без REST.
	if ed["parent_id"] != "feature_auth" || ed["title"] == nil || ed["branch"] != "feature/story_ws" {
		t.Fatalf("инкрементальные поля события: %+v", ed)
	}
}

func TestTasksWSScopedFilter(t *testing.T) {
	ts := newWSTestServer(t)
	defer ts.Close()

	// Подписка на конкретную фичу.
	c := dialTasksWS(t, ts, "?feature=feature_auth")
	defer c.conn.Close()

	if msg := c.readMessage(t); msg["type"] != "snapshot" {
		t.Fatalf("первое сообщение: %v", msg["type"])
	}

	// История внутри подписанной фичи — событие доставляется.
	resp, _ := apiDo(t, ts, "POST", "/api/tasks/story", map[string]any{
		"id": "story_scoped", "parent_id": "feature_auth", "title": "Scoped",
	}, apiToken())
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("создание: status %d", resp.StatusCode)
	}
	msg := c.readMessage(t)
	if msg["type"] != "batch" {
		t.Fatalf("сообщение: %v, want batch", msg["type"])
	}
	events, _ := msg["events"].([]any)
	ev, _ := events[0].(map[string]any)
	ed, _ := ev["data"].(map[string]any)
	if ed["id"] != "story_scoped" {
		t.Fatalf("событие: %+v", ed)
	}

	fmt.Fprint(io.Discard, "") // no-op: подсказка компилятору о симметрии импортов
}
