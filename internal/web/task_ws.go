// WebSocket /ws/tasks — real-time обновления таск-трекера. Минимальная
// реализация RFC 6455 без внешних зависимостей: handshake, текстовые кадры
// сервер→клиент (без маски) и чтение кадров клиента ради close/ping/pong.
// События из hub'а батчатся в окне не более одного кадра в секунду
// (debounce); при подключении клиент сразу получает snapshot дерева,
// поэтому отдельный REST-запрос не нужен. Опциональные query-параметры
// epic/feature ограничивают подписку поддеревом.
package web

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

	wsOpText  byte = 0x1
	wsOpClose byte = 0x8
	wsOpPing  byte = 0x9
	wsOpPong  byte = 0xA

	// wsMaxFrame — потолок размера кадра (события задач — маленький JSON).
	wsMaxFrame = 1 << 20
)

// taskWSFlushInterval — окно debounce: не более одного батча событий в секунду.
const taskWSFlushInterval = time.Second

// taskWSEventTypes — типы событий таск-трекера, транслируемые по /ws/tasks.
var taskWSEventTypes = map[string]bool{
	"task_created": true,
	"task_updated": true,
	"tree_synced":  true,
}

// handleTasksWS — WebSocket-upgrade и подписка на hub. До upgrade запрос
// уже прошёл через ServeHTTP (сессия, rate limit, аутентификация).
func (s *Server) handleTasksWS(w http.ResponseWriter, r *http.Request) {
	if s.tasks == nil {
		writeError(w, http.StatusNotImplemented, "таск-трекер не настроен")
		return
	}
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") ||
		!strings.Contains(strings.ToLower(r.Header.Get("Connection")), "upgrade") {
		writeError(w, http.StatusUpgradeRequired, "нужен заголовок Upgrade: websocket")
		return
	}
	key := r.Header.Get("Sec-WebSocket-Key")
	if key == "" {
		writeError(w, http.StatusBadRequest, "нет Sec-WebSocket-Key")
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		writeError(w, http.StatusInternalServerError, "hijack не поддерживается")
		return
	}
	conn, bufrw, err := hj.Hijack()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "upgrade: "+err.Error())
		return
	}

	sum := sha1.Sum([]byte(key + wsGUID))
	accept := base64.StdEncoding.EncodeToString(sum[:])
	_, _ = bufrw.WriteString("HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\nConnection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + accept + "\r\n\r\n")
	_ = bufrw.Flush()

	ch, unsub := s.hub.Subscribe(taskWSFilter(r))
	defer func() {
		unsub()
		_ = conn.Close()
	}()

	ww := &wsWriter{w: conn}
	// Начальный snapshot — клиент не делает отдельный REST-запрос.
	if tree, err := s.tasksTree(); err == nil {
		_ = ww.text(map[string]any{"type": "snapshot", "data": tree})
	}
	pumpTasksWS(r.Context(), ww, bufrw.Reader, ch)
}

// taskWSFilter — фильтр событий hub'а: только события таск-трекера; если задан
// epic/feature — только события, ссылающиеся на эти узлы (по id или parent_id).
func taskWSFilter(r *http.Request) func(Event) bool {
	epic := r.URL.Query().Get("epic")
	feature := r.URL.Query().Get("feature")
	return func(ev Event) bool {
		if !taskWSEventTypes[ev.Type] {
			return false
		}
		if epic == "" && feature == "" {
			return true
		}
		m, ok := ev.Data.(map[string]any)
		if !ok {
			return true
		}
		for _, k := range []string{"id", "parent_id"} {
			v, _ := m[k].(string)
			if v != "" && (v == epic || v == feature) {
				return true
			}
		}
		return false
	}
}

// wsWriter — запись кадров под блокировкой: текстовые кадры и pong пишутся
// из разных горутин.
type wsWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (ww *wsWriter) text(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return ww.frame(wsOpText, data)
}

func (ww *wsWriter) frame(opcode byte, payload []byte) error {
	ww.mu.Lock()
	defer ww.mu.Unlock()
	return wsWriteFrame(ww.w, opcode, payload)
}

// pumpTasksWS — жизненный цикл соединения: читает кадры клиента (close/ping),
// транслирует события hub'а. События копятся и уходят одним кадром не чаще,
// чем раз в taskWSFlushInterval (debounce).
func pumpTasksWS(ctx context.Context, ww *wsWriter, rd *bufio.Reader, ch <-chan Event) {
	clientDone := make(chan struct{})
	go func() {
		defer close(clientDone)
		for {
			op, payload, err := wsReadFrame(rd)
			if err != nil {
				return // соединение закрыто
			}
			switch op {
			case wsOpClose:
				_ = ww.frame(wsOpClose, payload) // best effort
				return
			case wsOpPing:
				_ = ww.frame(wsOpPong, payload)
			}
		}
	}()

	var pending []Event
	var timer *time.Timer
	var flushC <-chan time.Time // nil, пока таймер не запущен (select его игнорирует)
	flush := func() {
		if len(pending) == 0 {
			return
		}
		_ = ww.text(map[string]any{"type": "batch", "events": pending})
		pending = nil
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-clientDone:
			return
		case ev, ok := <-ch:
			if !ok {
				flush()
				_ = ww.frame(wsOpClose, nil)
				return
			}
			pending = append(pending, ev)
			if timer == nil {
				timer = time.NewTimer(taskWSFlushInterval)
				flushC = timer.C
			}
		case <-flushC:
			flush()
			timer.Stop()
			timer, flushC = nil, nil
		}
	}
}

// wsWriteFrame пишет один кадр (сервер→клиент — без маски).
func wsWriteFrame(w io.Writer, opcode byte, payload []byte) error {
	var hdr [10]byte
	n := 2
	hdr[0] = 0x80 | opcode
	switch {
	case len(payload) < 126:
		hdr[1] = byte(len(payload))
	case len(payload) <= 0xFFFF:
		hdr[1] = 126
		binary.BigEndian.PutUint16(hdr[2:4], uint16(len(payload)))
		n = 4
	default:
		hdr[1] = 127
		binary.BigEndian.PutUint64(hdr[2:10], uint64(len(payload)))
		n = 10
	}
	if _, err := w.Write(hdr[:n]); err != nil {
		return err
	}
	_, err := w.Write(payload)
	return err
}

// wsReadFrame читает один кадр клиента (payload размаскировывается).
// Фрагментированные сообщения не поддерживаются: браузеры шлют управляющие
// кадры целиком.
func wsReadFrame(rd *bufio.Reader) (opcode byte, payload []byte, err error) {
	var hdr [2]byte
	if _, err = io.ReadFull(rd, hdr[:]); err != nil {
		return 0, nil, err
	}
	opcode = hdr[0] & 0x0F
	masked := hdr[1]&0x80 != 0
	length := uint64(hdr[1] & 0x7F)
	switch length {
	case 126:
		var b [2]byte
		if _, err = io.ReadFull(rd, b[:]); err != nil {
			return 0, nil, err
		}
		length = uint64(binary.BigEndian.Uint16(b[:]))
	case 127:
		var b [8]byte
		if _, err = io.ReadFull(rd, b[:]); err != nil {
			return 0, nil, err
		}
		length = binary.BigEndian.Uint64(b[:])
	}
	if length > wsMaxFrame {
		return 0, nil, fmt.Errorf("web: ws: кадр %d байт", length)
	}
	payload = make([]byte, length)
	if _, err = io.ReadFull(rd, payload); err != nil {
		return 0, nil, err
	}
	if masked {
		var mk [4]byte
		if _, err = io.ReadFull(rd, mk[:]); err != nil {
			return 0, nil, err
		}
		for i := range payload {
			payload[i] ^= mk[i%4]
		}
	}
	return opcode, payload, nil
}
