package gateway_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/edge/gateway"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/bus"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

const testOrigin = "https://alca.test"

type fakeAuth struct {
	mu       sync.RWMutex
	sessions map[string]protocol.Principal
}

func newFakeAuth() *fakeAuth {
	return &fakeAuth{sessions: make(map[string]protocol.Principal)}
}

func (f *fakeAuth) set(token string, principal protocol.Principal) {
	f.mu.Lock()
	f.sessions[token] = principal
	f.mu.Unlock()
}

func (f *fakeAuth) revoke(token string) {
	f.mu.Lock()
	delete(f.sessions, token)
	f.mu.Unlock()
}

func (f *fakeAuth) AuthenticateDevice(ctx context.Context, token string) (protocol.Principal, error) {
	if err := ctx.Err(); err != nil {
		return protocol.Principal{}, err
	}
	f.mu.RLock()
	principal, ok := f.sessions[token]
	f.mu.RUnlock()
	if !ok {
		return protocol.Principal{}, &protocol.Error{Code: "unauthorized", MessageKey: "errors.unauthorized"}
	}
	return principal, nil
}

func addSession(auth *fakeAuth, token, userID, deviceID string, capabilities ...string) {
	auth.set(token, protocol.Principal{
		UserID:       userID,
		DeviceID:     deviceID,
		Role:         "member",
		Capabilities: capabilities,
	})
}

type testEnv struct {
	g       *gateway.Gateway
	handler http.Handler
	events  *bus.Bus
	auth    *fakeAuth
}

func newTestEnv(t *testing.T, origin string, auth *fakeAuth, setup func(*testing.T, *gateway.Gateway)) *testEnv {
	t.Helper()
	if auth == nil {
		auth = newFakeAuth()
	}
	instance := bus.New()
	gw := gateway.New(auth, instance.For("gateway"), gateway.Options{PublicOrigin: origin})
	if setup != nil {
		setup(t, gw)
	}
	handler := gw.Handler()

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := instance.Close(ctx); err != nil {
			t.Errorf("關閉 bus: %v", err)
		}
	})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := gw.Close(ctx); err != nil {
			t.Errorf("關閉 gateway: %v", err)
		}
	})

	return &testEnv{
		g:       gw,
		handler: handler,
		events:  instance,
		auth:    auth,
	}
}

func okHandler(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusOK)
}

func doRequest(handler http.Handler, method, path, origin, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if token != "" {
		req.AddCookie(&http.Cookie{Name: gateway.SessionCookieName, Value: token})
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func decodeError(t *testing.T, body []byte) protocol.Error {
	t.Helper()
	var response protocol.ErrorResponse
	if err := json.Unmarshal(body, &response); err != nil {
		t.Fatalf("解析錯誤回應: %v（body=%q）", err, string(body))
	}
	if response.Error == nil {
		t.Fatalf("錯誤回應缺少 error 欄位：%q", string(body))
	}
	return *response.Error
}

func TestOriginAndCookieFlags(t *testing.T) {
	auth := newFakeAuth()
	addSession(auth, "tok_1", "usr_1", "dev_1")
	env := newTestEnv(t, testOrigin, auth, func(t *testing.T, gw *gateway.Gateway) {
		t.Helper()
		authenticated := func(w http.ResponseWriter, _ *http.Request, _ protocol.Principal) {
			w.WriteHeader(http.StatusOK)
		}
		for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
			if err := gw.Register(method, "/api/v1/write", "", authenticated); err != nil {
				t.Fatalf("註冊 %s 路由: %v", method, err)
			}
		}
		if err := gw.Register(http.MethodGet, "/api/v1/read", "", authenticated); err != nil {
			t.Fatalf("註冊讀取路由: %v", err)
		}
		if err := gw.RegisterPublic(http.MethodPost, "/api/v1/pair", okHandler); err != nil {
			t.Fatalf("註冊配對路由: %v", err)
		}
		if err := gw.RegisterPublic(http.MethodPut, "/api/v1/public-write", okHandler); err != nil {
			t.Fatalf("註冊公開寫入路由: %v", err)
		}
		if err := gw.Register(http.MethodGet, "/api/v1/cookie", "", func(w http.ResponseWriter, _ *http.Request, _ protocol.Principal) {
			gateway.SetSessionCookie(w, "issued-session", time.Now().Add(time.Hour))
			gateway.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
		}); err != nil {
			t.Fatalf("註冊 cookie 路由: %v", err)
		}
		if err := gw.Register(http.MethodGet, "/api/v1/clear-cookie", "", func(w http.ResponseWriter, _ *http.Request, _ protocol.Principal) {
			gateway.ClearSessionCookie(w)
			gateway.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
		}); err != nil {
			t.Fatalf("註冊清除 cookie 路由: %v", err)
		}
	})

	writes := []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/v1/write"},
		{http.MethodPut, "/api/v1/write"},
		{http.MethodPatch, "/api/v1/write"},
		{http.MethodDelete, "/api/v1/write"},
		{http.MethodPost, "/api/v1/pair"},
		{http.MethodPut, "/api/v1/public-write"},
	}
	for _, tc := range writes {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			for _, origin := range []string{"", "https://evil.test"} {
				rec := doRequest(env.handler, tc.method, tc.path, origin, "tok_1")
				if rec.Code != http.StatusBadRequest {
					t.Fatalf("Origin %q：狀態碼=%d，期望 400；body=%s", origin, rec.Code, rec.Body.String())
				}
				if got := decodeError(t, rec.Body.Bytes()).Code; got != "invalid_request" {
					t.Errorf("Origin %q：錯誤碼=%q，期望 invalid_request", origin, got)
				}
			}
			rec := doRequest(env.handler, tc.method, tc.path, testOrigin, "tok_1")
			if rec.Code != http.StatusOK {
				t.Fatalf("正確 Origin：狀態碼=%d，期望 200；body=%s", rec.Code, rec.Body.String())
			}
		})
	}

	if rec := doRequest(env.handler, http.MethodGet, "/api/v1/read", "", "tok_1"); rec.Code != http.StatusOK {
		t.Fatalf("GET 不需要 Origin：狀態碼=%d，期望 200", rec.Code)
	}

	rec := doRequest(env.handler, http.MethodGet, "/api/v1/cookie", "", "tok_1")
	if rec.Code != http.StatusOK {
		t.Fatalf("設定 cookie：狀態碼=%d", rec.Code)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("Set-Cookie 數量=%d，期望 1", len(cookies))
	}
	cookie := cookies[0]
	if gateway.SessionCookieName != "alca_session" {
		t.Fatalf("SessionCookieName=%q，期望 alca_session", gateway.SessionCookieName)
	}
	if cookie.Name != "alca_session" {
		t.Errorf("cookie 名稱=%q，期望 alca_session", cookie.Name)
	}
	if cookie.Value != "issued-session" {
		t.Errorf("cookie 值=%q，期望 issued-session", cookie.Value)
	}
	if cookie.Path != "/" {
		t.Errorf("cookie Path=%q，期望 /", cookie.Path)
	}
	if !cookie.Secure || !cookie.HttpOnly {
		t.Errorf("cookie Secure=%v HttpOnly=%v，期望皆為 true", cookie.Secure, cookie.HttpOnly)
	}
	if cookie.SameSite != http.SameSiteStrictMode {
		t.Errorf("cookie SameSite=%v，期望 Strict", cookie.SameSite)
	}
	if cookie.Domain != "" {
		t.Errorf("cookie Domain=%q，期望 host-only（空）", cookie.Domain)
	}
	if raw := strings.ToLower(rec.Header().Get("Set-Cookie")); !strings.Contains(raw, "samesite=strict") {
		t.Errorf("Set-Cookie 缺少 SameSite=Strict：%q", raw)
	}

	clearRec := doRequest(env.handler, http.MethodGet, "/api/v1/clear-cookie", "", "tok_1")
	cleared := clearRec.Result().Cookies()
	if len(cleared) != 1 || cleared[0].Name != gateway.SessionCookieName {
		t.Fatalf("清除 cookie 回應不正確：%+v", cleared)
	}
	if cleared[0].MaxAge >= 0 || !cleared[0].Secure || !cleared[0].HttpOnly || cleared[0].SameSite != http.SameSiteStrictMode || cleared[0].Domain != "" {
		t.Errorf("清除 cookie 屬性不正確：%+v", cleared[0])
	}
}

func TestUnknownOrRevokedCookie401(t *testing.T) {
	auth := newFakeAuth()
	addSession(auth, "valid", "usr_1", "dev_1")
	addSession(auth, "revoked", "usr_1", "dev_2")
	env := newTestEnv(t, testOrigin, auth, func(t *testing.T, gw *gateway.Gateway) {
		t.Helper()
		if err := gw.Register(http.MethodGet, "/api/v1/me", "", func(w http.ResponseWriter, _ *http.Request, p protocol.Principal) {
			gateway.WriteJSON(w, http.StatusOK, map[string]string{"user_id": p.UserID})
		}); err != nil {
			t.Fatalf("註冊 /me: %v", err)
		}
	})

	auth.revoke("revoked")

	validReq := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
	validReq.AddCookie(&http.Cookie{Name: gateway.SessionCookieName, Value: "valid"})
	validRec := httptest.NewRecorder()
	env.handler.ServeHTTP(validRec, validReq)
	if validRec.Code != http.StatusOK {
		t.Fatalf("有效 cookie 狀態碼=%d，期望 200", validRec.Code)
	}

	cases := []struct {
		name  string
		token string
	}{
		{"缺少cookie", ""},
		{"未知cookie", "unknown-token"},
		{"已撤銷cookie", "revoked"},
	}
	for _, tc := range cases {
		for _, path := range []string{"/api/v1/me", "/api/v1/stream"} {
			t.Run(tc.name+" "+path, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodGet, path, nil)
				if tc.token != "" {
					req.AddCookie(&http.Cookie{Name: gateway.SessionCookieName, Value: tc.token})
				}
				rec := httptest.NewRecorder()
				env.handler.ServeHTTP(rec, req)
				body := rec.Body.Bytes()
				if rec.Code != http.StatusUnauthorized {
					t.Fatalf("狀態碼=%d，期望 401；body=%q", rec.Code, string(body))
				}
				if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
					t.Errorf("Content-Type=%q，期望 JSON", ct)
				}
				if got := decodeError(t, body).Code; got != "unauthorized" {
					t.Errorf("錯誤碼=%q，期望 unauthorized", got)
				}
			})
		}
	}
}

func TestRateLimits(t *testing.T) {
	setup := func(t *testing.T, gw *gateway.Gateway) {
		t.Helper()
		if err := gw.Register(http.MethodGet, "/api/v1/device", "", func(w http.ResponseWriter, _ *http.Request, _ protocol.Principal) {
			okHandler(w, nil)
		}); err != nil {
			t.Fatalf("註冊 device 路由: %v", err)
		}
		if err := gw.Register(http.MethodPost, "/api/v1/rooms/room_1/messages", "", func(w http.ResponseWriter, _ *http.Request, _ protocol.Principal) {
			okHandler(w, nil)
		}); err != nil {
			t.Fatalf("註冊 message 路由: %v", err)
		}
		if err := gw.RegisterPublic(http.MethodPost, "/api/v1/pair", okHandler); err != nil {
			t.Fatalf("註冊 pair 路由: %v", err)
		}
	}

	t.Run("每裝置每秒20次", func(t *testing.T) {
		auth := newFakeAuth()
		addSession(auth, "tok_a", "usr_1", "dev_a")
		addSession(auth, "tok_b", "usr_1", "dev_b")
		env := newTestEnv(t, testOrigin, auth, setup)

		for i := 0; i < 20; i++ {
			rec := doRequest(env.handler, http.MethodGet, "/api/v1/device", "", "tok_a")
			if rec.Code != http.StatusOK {
				t.Fatalf("第 %d 次請求狀態碼=%d，期望 200", i+1, rec.Code)
			}
		}
		limited := doRequest(env.handler, http.MethodGet, "/api/v1/device", "", "tok_a")
		if limited.Code != http.StatusTooManyRequests {
			t.Fatalf("第 21 次請求狀態碼=%d，期望 429", limited.Code)
		}
		if limited.Header().Get("Retry-After") == "" {
			t.Error("429 回應缺少 Retry-After")
		}
		if got := decodeError(t, limited.Body.Bytes()).Code; got != "rate_limited" {
			t.Errorf("錯誤碼=%q，期望 rate_limited", got)
		}
		other := doRequest(env.handler, http.MethodGet, "/api/v1/device", "", "tok_b")
		if other.Code != http.StatusOK {
			t.Fatalf("其他裝置狀態碼=%d，期望 200", other.Code)
		}
	})

	t.Run("每裝置每秒5則訊息", func(t *testing.T) {
		auth := newFakeAuth()
		addSession(auth, "tok_msg", "usr_1", "dev_msg")
		env := newTestEnv(t, testOrigin, auth, setup)

		for i := 0; i < 5; i++ {
			rec := doRequest(env.handler, http.MethodPost, "/api/v1/rooms/room_1/messages", testOrigin, "tok_msg")
			if rec.Code != http.StatusOK {
				t.Fatalf("第 %d 則訊息狀態碼=%d，期望 200", i+1, rec.Code)
			}
		}
		limited := doRequest(env.handler, http.MethodPost, "/api/v1/rooms/room_1/messages", testOrigin, "tok_msg")
		if limited.Code != http.StatusTooManyRequests {
			t.Fatalf("第 6 則訊息狀態碼=%d，期望 429", limited.Code)
		}
	})

	t.Run("配對每來源IP每分鐘5次", func(t *testing.T) {
		env := newTestEnv(t, testOrigin, nil, setup)
		sendPair := func(remoteAddr, forwardedFor string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/pair", nil)
			req.RemoteAddr = remoteAddr
			req.Header.Set("Origin", testOrigin)
			if forwardedFor != "" {
				req.Header.Set("X-Forwarded-For", forwardedFor)
			}
			rec := httptest.NewRecorder()
			env.handler.ServeHTTP(rec, req)
			return rec
		}

		for i := 0; i < 5; i++ {
			if rec := sendPair("192.0.2.10:4000", ""); rec.Code != http.StatusOK {
				t.Fatalf("第 %d 次配對狀態碼=%d，期望 200", i+1, rec.Code)
			}
		}
		limited := sendPair("192.0.2.10:4000", "203.0.113.99")
		if limited.Code != http.StatusTooManyRequests {
			t.Fatalf("第 6 次配對狀態碼=%d，期望 429（不可信任 X-Forwarded-For）", limited.Code)
		}
		if other := sendPair("192.0.2.11:4000", ""); other.Code != http.StatusOK {
			t.Fatalf("不同來源 IP 狀態碼=%d，期望 200", other.Code)
		}
	})
}

func TestRegisterAfterHandlerRejected(t *testing.T) {
	env := newTestEnv(t, testOrigin, nil, nil)
	err := env.g.Register(http.MethodGet, "/api/v1/late", "", func(http.ResponseWriter, *http.Request, protocol.Principal) {})
	if err == nil {
		t.Fatal("Handler 之後註冊路由應失敗")
	}
	if !strings.Contains(err.Error(), "啟動") {
		t.Fatalf("錯誤訊息未說明路由已啟動：%v", err)
	}
}
