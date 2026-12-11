package server

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Minimal RFC 6455 WebSocket server: only text snapshots downstream and
// ping/pong/close upstream are needed by the dashboard.
const (
	wsOpText  = 0x1
	wsOpClose = 0x8
	wsOpPing  = 0x9
	wsOpPong  = 0xA

	wsGUID          = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
	wsMaxFrameBytes = 1 << 20
	wsSendQueue     = 8
)

type wsClient struct {
	conn   net.Conn
	br     *bufio.Reader
	send   chan []byte
	writeM sync.Mutex
}

// Hub fans snapshots out to connected WebSocket clients.
type Hub struct {
	mu      sync.Mutex
	clients map[*wsClient]struct{}
}

func newHub() *Hub { return &Hub{clients: map[*wsClient]struct{}{}} }

// Count returns the number of connected clients.
func (h *Hub) Count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.clients)
}

func (h *Hub) add(c *wsClient) {
	h.mu.Lock()
	h.clients[c] = struct{}{}
	h.mu.Unlock()
}

func (h *Hub) remove(c *wsClient) {
	h.mu.Lock()
	if _, ok := h.clients[c]; ok {
		delete(h.clients, c)
		close(c.send)
		_ = c.conn.Close()
	}
	h.mu.Unlock()
}

// Broadcast queues a snapshot for every client, dropping frames for consumers
// that cannot keep up instead of blocking the sampler.
func (h *Hub) Broadcast(b []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.clients {
		select {
		case c.send <- b:
		default:
		}
	}
}

func (s *Server) broadcastSnapshot() {
	if s.hub.Count() == 0 {
		return
	}
	b, err := json.Marshal(s.snapshot(true, 80))
	if err != nil {
		return
	}
	s.hub.Broadcast(b)
}

func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	if !wsUpgrade(r) {
		writeError(w, http.StatusBadRequest, "websocket upgrade required")
		return
	}
	if r.Header.Get("Sec-WebSocket-Version") != "13" {
		w.Header().Set("Sec-WebSocket-Version", "13")
		writeError(w, http.StatusUpgradeRequired, "unsupported websocket version")
		return
	}
	key := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
	if key == "" || len(key) > 128 {
		writeError(w, http.StatusBadRequest, "missing Sec-WebSocket-Key")
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		writeError(w, http.StatusInternalServerError, "websocket not supported")
		return
	}
	conn, rw, err := hj.Hijack()
	if err != nil {
		log.Printf("[ws] hijack failed: %v", err)
		return
	}
	_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	accept := wsAcceptKey(key)
	if _, err := io.WriteString(conn,
		"HTTP/1.1 101 Switching Protocols\r\n"+
			"Upgrade: websocket\r\n"+
			"Connection: Upgrade\r\n"+
			"Sec-WebSocket-Accept: "+accept+"\r\n\r\n"); err != nil {
		_ = conn.Close()
		return
	}
	_ = conn.SetWriteDeadline(time.Time{})

	client := &wsClient{conn: conn, br: rw.Reader, send: make(chan []byte, wsSendQueue)}
	s.hub.add(client)
	go client.writeLoop()

	if b, err := json.Marshal(s.snapshot(true, 80)); err == nil {
		select {
		case client.send <- b:
		default:
		}
	}
	client.readLoop()
	s.hub.remove(client)
}

func wsUpgrade(r *http.Request) bool {
	return strings.EqualFold(r.Header.Get("Upgrade"), "websocket") &&
		headerHasToken(r.Header, "Connection", "upgrade")
}

func headerHasToken(h http.Header, key, token string) bool {
	for _, v := range h.Values(key) {
		for _, part := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(part), token) {
				return true
			}
		}
	}
	return false
}

func wsAcceptKey(key string) string {
	sum := sha1.Sum([]byte(key + wsGUID))
	return base64.StdEncoding.EncodeToString(sum[:])
}

func (c *wsClient) write(op byte, payload []byte) error {
	c.writeM.Lock()
	defer c.writeM.Unlock()
	_ = c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return writeWSFrame(c.conn, op, payload)
}

func (c *wsClient) writeLoop() {
	heartbeat := time.NewTicker(30 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case msg, ok := <-c.send:
			if !ok {
				return
			}
			if err := c.write(wsOpText, msg); err != nil {
				_ = c.conn.Close()
				return
			}
		case <-heartbeat.C:
			if err := c.write(wsOpPing, nil); err != nil {
				_ = c.conn.Close()
				return
			}
		}
	}
}

func (c *wsClient) readLoop() {
	for {
		op, payload, err := readWSFrame(c.br)
		if err != nil {
			return
		}
		switch op {
		case wsOpClose:
			_ = c.write(wsOpClose, payload)
			return
		case wsOpPing:
			_ = c.write(wsOpPong, payload)
		case wsOpPong:
			// keepalive reply
		}
	}
}

func writeWSFrame(w io.Writer, op byte, payload []byte) error {
	var head [10]byte
	head[0] = 0x80 | (op & 0x0f) // FIN + opcode
	n := len(payload)
	var headLen int
	switch {
	case n < 126:
		head[1] = byte(n)
		headLen = 2
	case n <= 0xffff:
		head[1] = 126
		binary.BigEndian.PutUint16(head[2:4], uint16(n))
		headLen = 4
	default:
		head[1] = 127
		binary.BigEndian.PutUint64(head[2:10], uint64(n))
		headLen = 10
	}
	buf := make([]byte, 0, headLen+n)
	buf = append(buf, head[:headLen]...)
	buf = append(buf, payload...)
	_, err := w.Write(buf)
	return err
}

func readWSFrame(r *bufio.Reader) (byte, []byte, error) {
	var head [2]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return 0, nil, err
	}
	if head[0]&0x70 != 0 {
		return 0, nil, errors.New("reserved bits set")
	}
	op := head[0] & 0x0f
	fin := head[0]&0x80 != 0
	masked := head[1]&0x80 != 0
	length := int64(head[1] & 0x7f)
	switch length {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(r, ext[:]); err != nil {
			return 0, nil, err
		}
		length = int64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(r, ext[:]); err != nil {
			return 0, nil, err
		}
		v := binary.BigEndian.Uint64(ext[:])
		if v > wsMaxFrameBytes {
			return 0, nil, errors.New("frame too large")
		}
		length = int64(v)
	}
	if length < 0 || length > wsMaxFrameBytes {
		return 0, nil, errors.New("frame too large")
	}
	if !fin && op >= 0x8 {
		return 0, nil, errors.New("fragmented control frame")
	}
	if !masked {
		return 0, nil, errors.New("client frames must be masked")
	}
	var mask [4]byte
	if _, err := io.ReadFull(r, mask[:]); err != nil {
		return 0, nil, err
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(r, payload); err != nil {
		return 0, nil, err
	}
	for i := range payload {
		payload[i] ^= mask[i%4]
	}
	return op, payload, nil
}
