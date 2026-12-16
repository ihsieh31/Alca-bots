package main

import (
	"bytes"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func doGet(t *testing.T, h http.Handler, target, host string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	if host != "" {
		req.Host = host
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func writeTurn(t *testing.T, dir string, turn turn) string {
	t.Helper()
	path := filepath.Join(dir, "m0-turn.json")
	data, err := json.Marshal(turn)
	if err != nil {
		t.Fatalf("marshal turn: %v", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write turn: %v", err)
	}
	return path
}

func TestValidateLoopbackAddr(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:7801", "[::1]:7801", "localhost:7801"} {
		if err := validateLoopbackAddr(addr); err != nil {
			t.Errorf("validateLoopbackAddr(%q) = %v, want nil", addr, err)
		}
	}
	for _, addr := range []string{"0.0.0.0:7801", ":7801", "192.168.1.10:7801", "[::]:7801", "127.0.0.1"} {
		if err := validateLoopbackAddr(addr); err == nil {
			t.Errorf("validateLoopbackAddr(%q) = nil, want error", addr)
		}
	}
}

func TestTokenValidation(t *testing.T) {
	h := newDiag(filepath.Join(t.TempDir(), "missing.json"), "", "s3cr3t", io.Discard).handler()

	for _, path := range []string{"/", "/report.json"} {
		if rec := doGet(t, h, path, "diag.example", nil); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s without token: status %d, want 404", path, rec.Code)
		}
		if rec := doGet(t, h, path+"?k=wrong", "diag.example", nil); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s?k=wrong: status %d, want 404", path, rec.Code)
		}
		if rec := doGet(t, h, path+"?k=s3cr3t", "diag.example", nil); rec.Code != http.StatusOK {
			t.Errorf("GET %s?k=s3cr3t: status %d, want 200", path, rec.Code)
		}
	}

	rec := doGet(t, h, "/healthz", "diag.example", nil)
	if rec.Code != http.StatusOK || rec.Body.String() != "ok" {
		t.Errorf("GET /healthz = %d %q, want 200 %q", rec.Code, rec.Body.String(), "ok")
	}
}

func TestPageWithoutTurn(t *testing.T) {
	var out bytes.Buffer
	d := newDiag(filepath.Join(t.TempDir(), "missing.json"), "", "tok", &out)
	d.now = func() time.Time { return time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC) }

	rec := doGet(t, d.handler(), "/?k=tok", "alca-spike.tailnet.ts.net", map[string]string{
		"X-Forwarded-Proto": "https",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"本次 run 尚未完成 M0-1",
		"2026-12-16T10:00:00Z",
		"alca-spike.tailnet.ts.net",
		"true",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body missing %q", want)
		}
	}
	if got, want := out.String(), "RESULT\tM0-4\tINFO\tpage served host=alca-spike.tailnet.ts.net tls=true\n"; got != want {
		t.Errorf("report output = %q, want %q", got, want)
	}
}

func TestPageWithTurnEscapesHTML(t *testing.T) {
	dir := t.TempDir()
	turnPath := writeTurn(t, dir, turn{
		RunID:         "run-1",
		Check:         "M0-1",
		SessionID:     `sess-<1>&"`,
		Answer:        `<script>alert("pwn")</script>` + "\n第二行",
		Engine:        "claude-code",
		EngineVersion: "1.2.3",
		OSUser:        "alcaspike-a",
		FinishedAt:    "2026-12-16T09:59:00+08:00",
	})

	var out bytes.Buffer
	d := newDiag(turnPath, "run-1", "tok", &out)
	d.now = func() time.Time { return time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC) }

	rec := doGet(t, d.handler(), "/?k=tok", "alca-spike.tailnet.ts.net", map[string]string{
		"X-Forwarded-Proto":    "https",
		"Tailscale-User-Login": "alice@example.com",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"claude-code",
		"1.2.3",
		"alcaspike-a",
		"2026-12-16T09:59:00&#43;08:00",
		"2026-12-16T10:00:00Z",
		"alca-spike.tailnet.ts.net",
		"alice@example.com",
		"sess-&lt;1&gt;&amp;",
		"&lt;script&gt;alert(",
		"第二行",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body missing %q", want)
		}
	}
	for _, unwanted := range []string{"<script>", "sess-<1>"} {
		if strings.Contains(body, unwanted) {
			t.Errorf("body contains unescaped %q", unwanted)
		}
	}
}

func TestReportJSON(t *testing.T) {
	dir := t.TempDir()
	turnPath := writeTurn(t, dir, turn{
		RunID:         "run-1",
		Check:         "M0-1",
		SessionID:     "sess-123",
		Answer:        "42",
		Engine:        "claude-code",
		EngineVersion: "1.2.3",
		OSUser:        "alcaspike-a",
		FinishedAt:    "2026-12-16T09:59:00+08:00",
	})

	var out bytes.Buffer
	d := newDiag(turnPath, "run-1", "tok", &out)
	d.now = func() time.Time { return time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC) }

	rec := doGet(t, d.handler(), "/report.json?k=tok", "alca-spike.tailnet.ts.net", map[string]string{
		"X-Forwarded-Proto":    "https",
		"Tailscale-User-Login": "alice@example.com",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var got reportJSON
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal report: %v", err)
	}
	want := reportJSON{
		TurnPresent:   true,
		Stale:         false,
		RunID:         "run-1",
		Check:         "M0-1",
		SessionID:     "sess-123",
		Answer:        "42",
		Engine:        "claude-code",
		EngineVersion: "1.2.3",
		OSUser:        "alcaspike-a",
		FinishedAt:    "2026-12-16T09:59:00+08:00",
		GeneratedAt:   "2026-12-16T10:00:00Z",
		Host:          "alca-spike.tailnet.ts.net",
		TLS:           true,
		TailscaleUser: "alice@example.com",
	}
	if got != want {
		t.Errorf("report = %+v, want %+v", got, want)
	}
}

func TestReportJSONWithoutTurn(t *testing.T) {
	d := newDiag(filepath.Join(t.TempDir(), "missing.json"), "", "tok", io.Discard)
	rec := doGet(t, d.handler(), "/report.json?k=tok", "diag.example", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var got reportJSON
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal report: %v", err)
	}
	if got.TurnPresent {
		t.Error("turn_present = true, want false")
	}
	if got.Stale {
		t.Error("stale = true, want false")
	}
	if got.TLS {
		t.Error("tls = true, want false")
	}
}

func TestPageStaleWhenRunIDMismatch(t *testing.T) {
	dir := t.TempDir()
	turnPath := writeTurn(t, dir, turn{
		RunID:         "2026-12-16T150000Z",
		Check:         "M0-1",
		SessionID:     "old-session",
		Answer:        "OLD-ANSWER",
		Engine:        "claude-code",
		EngineVersion: "1.2.3",
		OSUser:        "alcaspike-a",
		FinishedAt:    "2026-12-16T09:59:00+08:00",
	})
	d := newDiag(turnPath, "2026-12-16T151611Z", "tok", io.Discard)
	d.now = func() time.Time { return time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC) }

	rec := doGet(t, d.handler(), "/?k=tok", "alca-spike.tailnet.ts.net", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "本次 run 尚未完成 M0-1") {
		t.Errorf("body missing stale message")
	}
	for _, unwanted := range []string{"old-session", "OLD-ANSWER"} {
		if strings.Contains(body, unwanted) {
			t.Errorf("stale page leaked %q", unwanted)
		}
	}

	rec = doGet(t, d.handler(), "/report.json?k=tok", "alca-spike.tailnet.ts.net", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("report.json status = %d, want 200", rec.Code)
	}
	var got reportJSON
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal report: %v", err)
	}
	if !got.Stale {
		t.Error("stale = false, want true")
	}
	if got.TurnPresent {
		t.Error("turn_present = true, want false")
	}
	if got.SessionID != "" || got.Answer != "" {
		t.Errorf("stale report leaked turn data: %+v", got)
	}
}

func TestPageMatchingRunID(t *testing.T) {
	dir := t.TempDir()
	turnPath := writeTurn(t, dir, turn{
		RunID:     "2026-12-16T151611Z",
		Check:     "M0-1",
		SessionID: "sess-123",
		Answer:    "42",
	})
	d := newDiag(turnPath, "2026-12-16T151611Z", "tok", io.Discard)
	rec := doGet(t, d.handler(), "/?k=tok", "diag.example", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "sess-123") || !strings.Contains(body, "42") {
		t.Errorf("matching run_id should show turn: %s", body)
	}
	if strings.Contains(body, "本次 run 尚未完成 M0-1") {
		t.Errorf("matching run_id should not show stale message")
	}
}

func TestLoadTurnRequiresMatchingRunID(t *testing.T) {
	dir := t.TempDir()
	path := writeTurn(t, dir, turn{
		Check:     "M0-1",
		SessionID: "sess-old",
		Answer:    "old",
	})
	if _, present, stale, err := loadTurn(path, "2026-12-16T151611Z"); err != nil || present || !stale {
		t.Fatalf("loadTurn(mismatch) = present=%v stale=%v err=%v, want present=false stale=true", present, stale, err)
	}
	if _, present, stale, err := loadTurn(path, ""); err != nil || !present || stale {
		t.Fatalf("loadTurn(no run id) = present=%v stale=%v err=%v, want present=true stale=false", present, stale, err)
	}
}

func TestRequestDetailsTLS(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	if requestDetails(req).TLS {
		t.Error("plain request: TLS = true, want false")
	}

	req.TLS = &tls.ConnectionState{}
	if !requestDetails(req).TLS {
		t.Error("request with r.TLS: TLS = false, want true")
	}

	req2 := httptest.NewRequest(http.MethodGet, "/", nil)
	req2.Header.Set("X-Forwarded-Proto", "HTTPS")
	if !requestDetails(req2).TLS {
		t.Error("X-Forwarded-Proto https: TLS = false, want true")
	}

	req3 := httptest.NewRequest(http.MethodGet, "/", nil)
	req3.Header.Set("X-Forwarded-Proto", "http")
	if requestDetails(req3).TLS {
		t.Error("X-Forwarded-Proto http: TLS = true, want false")
	}
}

type fakeAddr string

func (a fakeAddr) Network() string { return "tcp" }
func (a fakeAddr) String() string  { return string(a) }

type blockingListener struct {
	closed chan struct{}
	once   sync.Once
}

func newBlockingListener() *blockingListener {
	return &blockingListener{closed: make(chan struct{})}
}

func (l *blockingListener) Accept() (net.Conn, error) {
	<-l.closed
	return nil, net.ErrClosed
}

func (l *blockingListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *blockingListener) Addr() net.Addr { return fakeAddr("127.0.0.1:0") }

func (l *blockingListener) isClosed() bool {
	select {
	case <-l.closed:
		return true
	default:
		return false
	}
}

func TestServeShutsDownAfterTTL(t *testing.T) {
	ln := newBlockingListener()
	d := newDiag(filepath.Join(t.TempDir(), "missing.json"), "", "tok", io.Discard)
	srv := &http.Server{Handler: d.handler()}
	done := make(chan error, 1)
	go func() {
		done <- serve(srv, ln, 150*time.Millisecond)
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve returned %v, want nil", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("serve did not stop after ttl")
	}

	if !ln.isClosed() {
		t.Fatal("listener was not closed after ttl")
	}
}

func TestNewToken(t *testing.T) {
	a, err := newToken()
	if err != nil {
		t.Fatalf("newToken: %v", err)
	}
	if len(a) != 32 {
		t.Fatalf("len(token) = %d, want 32 hex chars", len(a))
	}
	if _, err := hex.DecodeString(a); err != nil {
		t.Fatalf("token %q is not hex: %v", a, err)
	}
	b, err := newToken()
	if err != nil {
		t.Fatalf("newToken: %v", err)
	}
	if a == b {
		t.Fatalf("two generated tokens are equal: %q", a)
	}
}
