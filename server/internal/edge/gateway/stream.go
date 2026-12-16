package gateway

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

const (
	streamQueueCapacity     = 64
	streamHeartbeatInterval = 30 * time.Second
	streamRevokeInterval    = 500 * time.Millisecond
	streamDeltaInterval     = 50 * time.Millisecond
)

// streamHub 追蹤所有開啟中的 NDJSON 串流連線。
type streamHub struct {
	mu     sync.Mutex
	conns  map[*streamConn]struct{}
	closed bool
	wg     sync.WaitGroup
}

func newStreamHub() *streamHub {
	return &streamHub{conns: make(map[*streamConn]struct{})}
}

func (h *streamHub) register(conn *streamConn) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return false
	}
	h.conns[conn] = struct{}{}
	h.wg.Add(1)
	return true
}

func (h *streamHub) remove(conn *streamConn) {
	h.mu.Lock()
	if _, ok := h.conns[conn]; ok {
		delete(h.conns, conn)
		h.wg.Done()
	}
	h.mu.Unlock()
}

func (h *streamHub) snapshot() []*streamConn {
	h.mu.Lock()
	defer h.mu.Unlock()
	conns := make([]*streamConn, 0, len(h.conns))
	for conn := range h.conns {
		conns = append(conns, conn)
	}
	return conns
}

func (h *streamHub) isClosed() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.closed
}

func (h *streamHub) close() {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	h.closed = true
	conns := make([]*streamConn, 0, len(h.conns))
	for conn := range h.conns {
		conns = append(conns, conn)
	}
	h.mu.Unlock()
	for _, conn := range conns {
		conn.close()
	}
}

func (h *streamHub) wait(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		h.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type runDeltaState struct {
	attemptID string
	seqs      map[string]int64
	text      string
	pending   []protocol.StreamLine
}

type streamConn struct {
	hub      *streamHub
	userID   string
	deviceID string
	token    string

	queue     chan protocol.StreamLine
	done      chan struct{}
	closeOnce sync.Once
	overflow  atomic.Bool

	deltaMu sync.Mutex
	deltas  map[string]*runDeltaState
}

func newStreamConn(hub *streamHub, userID, deviceID, token string) *streamConn {
	return &streamConn{
		hub:      hub,
		userID:   userID,
		deviceID: deviceID,
		token:    token,
		queue:    make(chan protocol.StreamLine, streamQueueCapacity),
		done:     make(chan struct{}),
		deltas:   make(map[string]*runDeltaState),
	}
}

func (c *streamConn) close() {
	c.closeOnce.Do(func() { close(c.done) })
}

func (c *streamConn) enqueue(line protocol.StreamLine) {
	select {
	case <-c.done:
		return
	default:
	}
	select {
	case c.queue <- line:
	default:
		c.overflow.Store(true)
	}
}

func (c *streamConn) enqueueRefresh(resource string) {
	c.enqueue(protocol.StreamLine{Type: "refresh", Resource: resource})
}

// addDelta 累積同一 run＋attempt 的文字；attempt 換了先保存舊 attempt 的片段，
// 新 attempt 的 seq 從 1 重新開始。
func (c *streamConn) addDelta(runID, attemptID, text string) {
	if text == "" {
		return
	}
	c.deltaMu.Lock()
	defer c.deltaMu.Unlock()
	state, ok := c.deltas[runID]
	if !ok {
		state = &runDeltaState{attemptID: attemptID, seqs: make(map[string]int64)}
		c.deltas[runID] = state
	}
	if state.attemptID != attemptID {
		state.pending = append(state.pending, state.flushCurrent(runID)...)
		state.attemptID = attemptID
	}
	state.text += text
}

func (c *streamConn) flushDeltas() []protocol.StreamLine {
	c.deltaMu.Lock()
	defer c.deltaMu.Unlock()
	if len(c.deltas) == 0 {
		return nil
	}
	var lines []protocol.StreamLine
	for runID, state := range c.deltas {
		lines = append(lines, state.pending...)
		state.pending = nil
		lines = append(lines, state.flushCurrent(runID)...)
	}
	return lines
}

func (s *runDeltaState) flushCurrent(runID string) []protocol.StreamLine {
	if s.text == "" {
		return nil
	}
	s.seqs[s.attemptID]++
	line := protocol.StreamLine{
		Type:      "run.delta",
		RunID:     runID,
		AttemptID: s.attemptID,
		Seq:       s.seqs[s.attemptID],
		Text:      s.text,
	}
	s.text = ""
	return []protocol.StreamLine{line}
}

func (g *Gateway) serveStream(w http.ResponseWriter, r *http.Request, p protocol.Principal) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		WriteError(w, &protocol.Error{Code: "internal", MessageKey: "errors.internal"})
		return
	}
	token, _ := sessionTokenFromContext(r.Context())
	conn := newStreamConn(g.hub, p.UserID, p.DeviceID, token)
	// 先完成訂閱（登記連線）再送 ready，避免 ready 與首個事件之間漏收。
	if !g.hub.register(conn) {
		WriteError(w, &protocol.Error{Code: "unavailable", MessageKey: "errors.unavailable"})
		return
	}
	defer func() {
		conn.close()
		g.hub.remove(conn)
	}()

	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	if err := writeStreamLine(w, flusher, protocol.StreamLine{Type: "ready"}); err != nil {
		return
	}

	heartbeat := time.NewTicker(streamHeartbeatInterval)
	defer heartbeat.Stop()
	revokeCheck := time.NewTicker(streamRevokeInterval)
	defer revokeCheck.Stop()
	deltaTicker := time.NewTicker(streamDeltaInterval)
	defer deltaTicker.Stop()

	ctx := r.Context()
	for {
		if conn.overflow.Swap(false) {
			if err := writeStreamLine(w, flusher, protocol.StreamLine{Type: "refresh", Resource: "all"}); err != nil {
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-conn.done:
			return
		case line := <-conn.queue:
			if err := writeStreamLine(w, flusher, line); err != nil {
				return
			}
		case <-deltaTicker.C:
			for _, line := range conn.flushDeltas() {
				if err := writeStreamLine(w, flusher, line); err != nil {
					return
				}
			}
		case <-revokeCheck.C:
			if !g.stillAuthenticated(ctx, conn) {
				return
			}
		case <-heartbeat.C:
			if err := writeStreamLine(w, flusher, protocol.StreamLine{Type: "heartbeat"}); err != nil {
				return
			}
			if !g.stillAuthenticated(ctx, conn) {
				return
			}
		}
	}
}

func (g *Gateway) stillAuthenticated(ctx context.Context, conn *streamConn) bool {
	if g.auth == nil {
		return false
	}
	principal, err := g.auth.AuthenticateDevice(ctx, conn.token)
	if err != nil {
		if ctx.Err() == nil {
			slog.Info("gateway 關閉已失效的串流", "module", "gateway", "code", "unauthorized")
		}
		return false
	}
	return principal.UserID == conn.userID && principal.DeviceID == conn.deviceID
}

func writeStreamLine(w http.ResponseWriter, flusher http.Flusher, line protocol.StreamLine) error {
	data, err := json.Marshal(line)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if _, err := w.Write(data); err != nil {
		return err
	}
	flusher.Flush()
	return nil
}
