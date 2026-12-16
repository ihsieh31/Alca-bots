package gateway_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/edge/gateway"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/bus"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

type streamResult struct {
	line protocol.StreamLine
	err  error
}

type streamClient struct {
	writer *streamResponseWriter
	lines  chan streamResult
}

type streamResponseWriter struct {
	header  http.Header
	pipe    *io.PipeWriter
	started chan struct{}
	once    sync.Once

	mu     sync.Mutex
	status int
}

func newStreamResponseWriter(pipe *io.PipeWriter) *streamResponseWriter {
	return &streamResponseWriter{
		header:  make(http.Header),
		pipe:    pipe,
		started: make(chan struct{}),
	}
}

func (w *streamResponseWriter) Header() http.Header { return w.header }

func (w *streamResponseWriter) WriteHeader(status int) {
	w.mu.Lock()
	if w.status == 0 {
		w.status = status
	}
	w.mu.Unlock()
	w.once.Do(func() { close(w.started) })
}

func (w *streamResponseWriter) Write(data []byte) (int, error) {
	return w.pipe.Write(data)
}

func (w *streamResponseWriter) Flush() {}

func (w *streamResponseWriter) Status() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.status
}

func openStream(t *testing.T, env *testEnv, token string) *streamClient {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodGet, "/api/v1/stream", nil).WithContext(ctx)
	req.AddCookie(&http.Cookie{Name: gateway.SessionCookieName, Value: token})

	reader, writer := io.Pipe()
	response := newStreamResponseWriter(writer)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer writer.Close()
		env.handler.ServeHTTP(response, req)
	}()

	select {
	case <-response.started:
	case <-done:
		t.Fatal("串流處理常式在送出 header 前就結束")
	case <-time.After(2 * time.Second):
		t.Fatal("等待串流 header 逾時")
	}
	if status := response.Status(); status != http.StatusOK {
		_ = reader.Close()
		<-done
		t.Fatalf("串流狀態碼=%d，期望 200", status)
	}

	client := &streamClient{writer: response, lines: make(chan streamResult, 32)}
	go func() {
		defer close(client.lines)
		decoder := json.NewDecoder(reader)
		for {
			var line protocol.StreamLine
			if err := decoder.Decode(&line); err != nil {
				client.lines <- streamResult{err: err}
				return
			}
			client.lines <- streamResult{line: line}
		}
	}()
	t.Cleanup(func() {
		cancel()
		_ = reader.Close()
		_ = writer.Close()
		<-done
	})
	return client
}

func (c *streamClient) expectLine(t *testing.T, timeout time.Duration) protocol.StreamLine {
	t.Helper()
	select {
	case result, ok := <-c.lines:
		if !ok {
			t.Fatal("串流已關閉，期望收到訊息")
		}
		if result.err != nil {
			t.Fatalf("讀取串流失敗: %v", result.err)
		}
		return result.line
	case <-time.After(timeout):
		t.Fatalf("等待串流訊息逾時（%s）", timeout)
		return protocol.StreamLine{}
	}
}

func (c *streamClient) expectNone(t *testing.T, wait time.Duration) {
	t.Helper()
	select {
	case result, ok := <-c.lines:
		if !ok {
			t.Fatal("串流已關閉，期望保持開啟")
		}
		if result.err != nil {
			t.Fatalf("串流發生錯誤: %v", result.err)
		}
		t.Fatalf("收到未預期訊息: %+v", result.line)
	case <-time.After(wait):
	}
}

func (c *streamClient) expectEOF(t *testing.T, timeout time.Duration) {
	t.Helper()
	select {
	case result, ok := <-c.lines:
		if !ok {
			return
		}
		if result.err == nil {
			t.Fatalf("收到未預期訊息 %+v，期望串流關閉", result.line)
		}
		if !errors.Is(result.err, io.EOF) && !errors.Is(result.err, io.ErrUnexpectedEOF) {
			t.Fatalf("串流關閉錯誤=%v，期望 EOF", result.err)
		}
	case <-time.After(timeout):
		t.Fatalf("等待串流關閉逾時（%s）", timeout)
	}
}

func publishEvent(t *testing.T, instance *bus.Bus, module string, kind bus.EventType, users []string, payload any) {
	t.Helper()
	raw, err := bus.MarshalPayload(payload)
	if err != nil {
		t.Fatalf("序列化 %s payload: %v", kind, err)
	}
	event, err := bus.NewEvent(kind, users, raw)
	if err != nil {
		t.Fatalf("建立 %s 事件: %v", kind, err)
	}
	if err := instance.For(module).Publish(context.Background(), event); err != nil {
		t.Fatalf("發佈 %s: %v", kind, err)
	}
}

func publishRunDelta(t *testing.T, instance *bus.Bus, userID, runID, attemptID, text string) {
	t.Helper()
	publishEvent(t, instance, "orchestrator", bus.RunEvent, []string{userID}, bus.RunEventEvent{
		RunID: runID,
		EngineEvent: protocol.AttemptEvent{
			RunID:     runID,
			AttemptID: attemptID,
			Event:     protocol.EngineEvent{Type: "text.delta", Text: text},
		},
	})
}

func expectLineType(t *testing.T, line protocol.StreamLine, kind, resource string) {
	t.Helper()
	if line.Type != kind {
		t.Fatalf("訊息 type=%q，期望 %q：%+v", line.Type, kind, line)
	}
	if resource != "" && line.Resource != resource {
		t.Fatalf("訊息 resource=%q，期望 %q：%+v", line.Resource, resource, line)
	}
}

func expectDelta(t *testing.T, line protocol.StreamLine, runID, attemptID string, seq int64, text string) {
	t.Helper()
	if line.Type != "run.delta" || line.RunID != runID || line.AttemptID != attemptID || line.Seq != seq || line.Text != text {
		t.Fatalf("run.delta=%+v，期望 run=%s attempt=%s seq=%d text=%q", line, runID, attemptID, seq, text)
	}
}

func TestStreamReadyAfterSubscribe(t *testing.T) {
	auth := newFakeAuth()
	addSession(auth, "tok_1", "usr_1", "dev_1")
	env := newTestEnv(t, testOrigin, auth, nil)

	stream := openStream(t, env, "tok_1")
	if got := stream.writer.Header().Get("Content-Type"); got != "application/x-ndjson" {
		t.Errorf("Content-Type=%q，期望 application/x-ndjson", got)
	}
	if got := stream.writer.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control=%q，期望 no-store", got)
	}
	if got := stream.writer.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options=%q，期望 nosniff", got)
	}

	ready := stream.expectLine(t, 2*time.Second)
	expectLineType(t, ready, "ready", "")

	publishEvent(t, env.events, "messaging", bus.MessageCreated, []string{"usr_1"}, bus.MessageCreatedEvent{
		RoomID: "room_1", MessageID: "msg_1", Author: "usr_1",
	})
	refresh := stream.expectLine(t, 2*time.Second)
	expectLineType(t, refresh, "refresh", "messages")

	if err := env.g.Refresh(context.Background(), "usr_1", "bots"); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	manual := stream.expectLine(t, 2*time.Second)
	expectLineType(t, manual, "refresh", "bots")

	if err := env.g.Refresh(context.Background(), "usr_2", "bots"); err != nil {
		t.Fatalf("Refresh 其他使用者: %v", err)
	}
	stream.expectNone(t, 150*time.Millisecond)
}

func TestStreamFiltersUsersAndAttemptDeltas(t *testing.T) {
	auth := newFakeAuth()
	addSession(auth, "tok_1", "usr_1", "dev_1")
	addSession(auth, "tok_2", "usr_2", "dev_2")
	env := newTestEnv(t, testOrigin, auth, nil)

	first := openStream(t, env, "tok_1")
	second := openStream(t, env, "tok_2")
	expectLineType(t, first.expectLine(t, 2*time.Second), "ready", "")
	expectLineType(t, second.expectLine(t, 2*time.Second), "ready", "")

	publishEvent(t, env.events, "messaging", bus.MessageCreated, []string{"usr_1"}, bus.MessageCreatedEvent{
		RoomID: "room_1", MessageID: "msg_1", Author: "usr_1",
	})
	expectLineType(t, first.expectLine(t, 2*time.Second), "refresh", "messages")
	second.expectNone(t, 120*time.Millisecond)

	publishRunDelta(t, env.events, "usr_1", "run_1", "att_1", "Hel")
	publishRunDelta(t, env.events, "usr_1", "run_1", "att_1", "lo")
	expectDelta(t, first.expectLine(t, 2*time.Second), "run_1", "att_1", 1, "Hello")

	publishRunDelta(t, env.events, "usr_1", "run_1", "att_1", " world")
	expectDelta(t, first.expectLine(t, 2*time.Second), "run_1", "att_1", 2, " world")

	publishRunDelta(t, env.events, "usr_1", "run_1", "att_2", "Again")
	expectDelta(t, first.expectLine(t, 2*time.Second), "run_1", "att_2", 1, "Again")

	publishRunDelta(t, env.events, "usr_1", "run_1", "att_2", "old")
	publishRunDelta(t, env.events, "usr_1", "run_1", "att_3", "new")
	expectDelta(t, first.expectLine(t, 2*time.Second), "run_1", "att_2", 2, "old")
	expectDelta(t, first.expectLine(t, 2*time.Second), "run_1", "att_3", 1, "new")

	publishEvent(t, env.events, "orchestrator", bus.RunEvent, []string{"usr_1"}, bus.RunEventEvent{
		RunID: "run_1",
		EngineEvent: protocol.AttemptEvent{
			RunID:     "run_1",
			AttemptID: "att_3",
			Event:     protocol.EngineEvent{Type: "done", Status: "completed", FinalText: "完成"},
		},
	})
	expectLineType(t, first.expectLine(t, 2*time.Second), "refresh", "runs")
	second.expectNone(t, 150*time.Millisecond)

	if err := env.g.Refresh(context.Background(), "usr_2", "bots"); err != nil {
		t.Fatalf("Refresh usr_2: %v", err)
	}
	expectLineType(t, second.expectLine(t, 2*time.Second), "refresh", "bots")
	first.expectNone(t, 150*time.Millisecond)
}

func TestStreamRevocationClosesConnection(t *testing.T) {
	auth := newFakeAuth()
	addSession(auth, "tok_d1", "usr_1", "dev_1")
	addSession(auth, "tok_d2", "usr_1", "dev_2")
	addSession(auth, "tok_other", "usr_2", "dev_3")
	env := newTestEnv(t, testOrigin, auth, nil)

	revoked := openStream(t, env, "tok_d1")
	sibling := openStream(t, env, "tok_d2")
	other := openStream(t, env, "tok_other")
	expectLineType(t, revoked.expectLine(t, 2*time.Second), "ready", "")
	expectLineType(t, sibling.expectLine(t, 2*time.Second), "ready", "")
	expectLineType(t, other.expectLine(t, 2*time.Second), "ready", "")

	publishEvent(t, env.events, "identity", bus.DeviceRevoked, []string{"usr_1"}, bus.DeviceRevokedEvent{
		UserID: "usr_1", DeviceID: "dev_1",
	})
	revoked.expectEOF(t, 2*time.Second)
	expectLineType(t, sibling.expectLine(t, 2*time.Second), "refresh", "devices")
	other.expectNone(t, 120*time.Millisecond)

	auth.revoke("tok_d2")
	start := time.Now()
	sibling.expectEOF(t, 2*time.Second)
	if elapsed := time.Since(start); elapsed > 1500*time.Millisecond {
		t.Errorf("撤銷後關閉串流耗時 %s，超過 1.5 秒", elapsed)
	}

	publishEvent(t, env.events, "messaging", bus.MessageCreated, []string{"usr_2"}, bus.MessageCreatedEvent{
		RoomID: "room_2", MessageID: "msg_2", Author: "usr_2",
	})
	expectLineType(t, other.expectLine(t, 2*time.Second), "refresh", "messages")
}
