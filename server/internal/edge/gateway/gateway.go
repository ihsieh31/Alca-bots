// Package gateway 提供手機 Web UI、REST 與 HTTP 串流共用的邊界層。
// 本套件只負責認證、同源檢查、限流、路由與事件串流；業務規則留在各領域模組。
package gateway

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/bus"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

// Authenticator 驗證裝置 session；由 identity.Sessions 實作。
type Authenticator interface {
	AuthenticateDevice(context.Context, string) (protocol.Principal, error)
}

// Options 是 gateway 的啟動設定。
type Options struct {
	PublicOrigin string
	Static       fs.FS
}

// HTTP_ROUTE：archcheck 會掃描 gateway 原始碼中的路由字串，確認契約路由已註冊。
const (
	RouteMe                  = "/me"
	RouteRooms               = "/rooms"
	RouteRoomMessages        = "/rooms/{id}/messages"
	RouteRuns                = "/runs"
	RouteRun                 = "/runs/{id}"
	RouteRunsQuery           = "/runs?room_id=…"
	RouteRunCancel           = "/runs/{id}/cancel"
	RouteRunResume           = "/runs/{id}/resume"
	RouteStream              = "/stream"
	RouteAccessRequests      = "/access-requests"
	RouteAccessRequestDecide = "/access-requests/{id}/decide"
	RouteAccessRequestCancel = "/access-requests/{id}/cancel"
	RouteDelivery            = "/deliveries/{id}?name=<manifest中的顯示名>"
	RouteDevices             = "/devices"
	RouteDevice              = "/devices/{id}"
	RouteCredentialLogin     = "/credentials/login"
	RouteCredentialComplete  = "/credentials/login/{session}/complete"
	RouteAdminUsers          = "/admin/users"
	RouteAdminUser           = "/admin/users/{id}"
	RouteAdminInvite         = "/admin/users/{id}/invite"
	RouteFiles               = "/files"
	RouteAdminPolicies       = "/admin/policies"
)

// Gateway 是邊界層的入口；Register 只在啟動時呼叫。
type Gateway struct {
	auth   Authenticator
	events *bus.Client
	opts   Options

	mu      sync.Mutex
	mux     *http.ServeMux
	routes  map[string]bool
	started bool
	closed  bool
	unsub   bus.Unsubscribe

	hub     *streamHub
	limiter *rateLimiter
}

// New 建立 gateway，並訂閱 C4 中 gateway 的所有 M1 事件。
// 靜態檔（GET /）與串流（GET /api/v1/stream）由本套件自己註冊。
func New(auth Authenticator, events *bus.Client, opts Options) *Gateway {
	opts.PublicOrigin = strings.TrimRight(strings.TrimSpace(opts.PublicOrigin), "/")
	g := &Gateway{
		auth:    auth,
		events:  events,
		opts:    opts,
		mux:     http.NewServeMux(),
		routes:  make(map[string]bool),
		hub:     newStreamHub(),
		limiter: newRateLimiter(time.Now),
	}

	if err := g.RegisterPublic(http.MethodGet, "/", g.serveStatic); err != nil {
		panic(fmt.Sprintf("gateway: 註冊靜態路由失敗: %v", err))
	}
	if err := g.Register(http.MethodGet, "/api/v1/stream", "", func(w http.ResponseWriter, r *http.Request, p protocol.Principal) {
		g.serveStream(w, r, p)
	}); err != nil {
		panic(fmt.Sprintf("gateway: 註冊串流路由失敗: %v", err))
	}

	if events != nil {
		unsub, err := events.Subscribe([]bus.EventType{
			bus.DevicePaired,
			bus.DeviceRevoked,
			bus.BotCreated,
			bus.RoomCreated,
			bus.RoomUpdated,
			bus.MessageCreated,
			bus.RunStateChanged,
			bus.RunEvent,
			bus.FileDelivered,
			bus.AccessRequested,
			bus.AccessResolved,
			bus.CredentialAdded,
			bus.CredentialStatusChanged,
			bus.PolicyChanged,
			bus.AuditAppended,
		}, g.handleBusEvent, bus.SubOptions{Capacity: 256})
		if err != nil {
			panic(fmt.Sprintf("gateway: 訂閱事件失敗: %v", err))
		}
		g.unsub = unsub
	}
	return g
}

// Handler 回傳 gateway 的 HTTP handler；第一次呼叫後不允許再註冊路由。
func (g *Gateway) Handler() http.Handler {
	g.mu.Lock()
	g.started = true
	g.mu.Unlock()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				slog.Error("gateway 處理請求發生 panic", "module", "gateway", "code", "internal")
				WriteError(w, &protocol.Error{Code: "internal", MessageKey: "errors.internal"})
			}
		}()
		g.mux.ServeHTTP(w, r)
	})
}

// Register 註冊需要裝置 session 的 API 路由。path 是完整路徑（例如 /api/v1/rooms）。
// capability 為空字串表示任何已認證裝置皆可呼叫；非空時要求 Principal 明確擁有該能力。
func (g *Gateway) Register(method, path, capability string, h func(http.ResponseWriter, *http.Request, protocol.Principal)) error {
	if h == nil {
		return errors.New("gateway: handler 不可為 nil")
	}
	wrapped := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.serveAuthenticated(w, r, capability, h)
	})
	return g.addRoute(method, path, wrapped)
}

// RegisterPublic 註冊不需要裝置 session 的公開路由（例如配對）。
// 寫入方法仍要求同源 Origin；POST /api/v1/pair 另套用來源 IP 每分鐘 5 次限流。
func (g *Gateway) RegisterPublic(method, path string, h http.HandlerFunc) error {
	if h == nil {
		return errors.New("gateway: handler 不可為 nil")
	}
	upper := strings.ToUpper(strings.TrimSpace(method))
	pairRoute := upper == http.MethodPost && path == "/api/v1/pair"
	wrapped := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isWriteMethod(r.Method) && !g.validOrigin(r) {
			WriteError(w, &protocol.Error{Code: "invalid_request", MessageKey: "errors.invalid_origin"})
			return
		}
		if pairRoute {
			if ok, retry := g.limiter.allow(rateClassPair, ClientIP(r)); !ok {
				writeRateLimited(w, retry)
				return
			}
		}
		h(w, r)
	})
	return g.addRoute(method, path, wrapped)
}

// Refresh 只對指定使用者的連線推送 refresh；不帶任何私人內容。
func (g *Gateway) Refresh(ctx context.Context, userID, resource string) error {
	if strings.TrimSpace(userID) == "" || strings.TrimSpace(resource) == "" {
		return &protocol.Error{Code: "invalid_request", MessageKey: "errors.invalid_request"}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if g.hub.isClosed() {
		return errors.New("gateway: 已關閉")
	}
	for _, conn := range g.hub.snapshot() {
		if conn.userID == userID {
			conn.enqueueRefresh(resource)
		}
	}
	return nil
}

// Close 取消事件訂閱並關閉所有串流；可重複呼叫。
func (g *Gateway) Close(ctx context.Context) error {
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return nil
	}
	g.closed = true
	unsub := g.unsub
	g.unsub = nil
	g.mu.Unlock()

	if unsub != nil {
		unsub()
	}
	g.hub.close()
	return g.hub.wait(ctx)
}

func (g *Gateway) addRoute(method, path string, h http.Handler) error {
	upper := strings.ToUpper(strings.TrimSpace(method))
	if !validMethod(upper) {
		return fmt.Errorf("gateway: 不支援的 HTTP 方法 %q", method)
	}
	if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, " \t\r\n") {
		return fmt.Errorf("gateway: 路徑 %q 不合法", path)
	}
	key := upper + " " + path

	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return errors.New("gateway: 已關閉")
	}
	if g.started {
		return errors.New("gateway: 路由已啟動，不可再註冊")
	}
	if g.routes[key] {
		return fmt.Errorf("gateway: 路由 %s 重複註冊", key)
	}
	if err := g.handleLocked(key, h); err != nil {
		return err
	}
	g.routes[key] = true
	return nil
}

func (g *Gateway) handleLocked(pattern string, h http.Handler) (err error) {
	defer func() {
		if rec := recover(); rec != nil {
			err = fmt.Errorf("gateway: 路由 %s 衝突: %v", pattern, rec)
		}
	}()
	g.mux.Handle(pattern, h)
	return nil
}

func validMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

func (g *Gateway) serveStatic(w http.ResponseWriter, r *http.Request) {
	if g.opts.Static == nil {
		http.NotFound(w, r)
		return
	}
	http.FileServerFS(g.opts.Static).ServeHTTP(w, r)
}

// handleBusEvent 把 C4 的領域事件轉成 refresh 或 run.delta；只按 user_ids 分流。
func (g *Gateway) handleBusEvent(_ context.Context, ev bus.Event) {
	if len(ev.UserIDs) == 0 {
		return
	}
	users := make(map[string]struct{}, len(ev.UserIDs))
	for _, id := range ev.UserIDs {
		if id != "" {
			users[id] = struct{}{}
		}
	}
	if len(users) == 0 {
		return
	}
	conns := g.hub.snapshot()
	if len(conns) == 0 {
		return
	}

	switch ev.Type {
	case bus.RunEvent:
		var payload bus.RunEventEvent
		if err := decodeEventPayload(ev.Payload, &payload); err != nil {
			slog.Error("gateway 解析 run.event 失敗", "module", "gateway", "code", "invalid_event")
			return
		}
		attempt := payload.EngineEvent
		runID := attempt.RunID
		if runID == "" {
			runID = payload.RunID
		}
		if attempt.Event.Type == "text.delta" {
			if runID == "" || attempt.AttemptID == "" || attempt.Event.Text == "" {
				return
			}
			for _, conn := range conns {
				if _, ok := users[conn.userID]; ok {
					conn.addDelta(runID, attempt.AttemptID, attempt.Event.Text)
				}
			}
			return
		}
		for _, conn := range conns {
			if _, ok := users[conn.userID]; ok {
				conn.enqueueRefresh("runs")
			}
		}
	case bus.DeviceRevoked:
		var payload bus.DeviceRevokedEvent
		if err := decodeEventPayload(ev.Payload, &payload); err != nil {
			slog.Error("gateway 解析 device.revoked 失敗", "module", "gateway", "code", "invalid_event")
			return
		}
		for _, conn := range conns {
			if _, ok := users[conn.userID]; !ok {
				continue
			}
			if payload.DeviceID != "" && conn.deviceID == payload.DeviceID {
				conn.close()
				continue
			}
			conn.enqueueRefresh("devices")
		}
	default:
		resource, ok := refreshResourceFor(ev.Type)
		if !ok {
			return
		}
		for _, conn := range conns {
			if _, ok := users[conn.userID]; ok {
				conn.enqueueRefresh(resource)
			}
		}
	}
}

func refreshResourceFor(kind bus.EventType) (string, bool) {
	switch kind {
	case bus.DevicePaired, bus.DeviceRevoked:
		return "devices", true
	case bus.BotCreated:
		return "bots", true
	case bus.RoomCreated, bus.RoomUpdated:
		return "rooms", true
	case bus.MessageCreated:
		return "messages", true
	case bus.RunStateChanged:
		return "runs", true
	case bus.FileDelivered:
		return "files", true
	case bus.AccessRequested, bus.AccessResolved:
		return "requests", true
	case bus.CredentialAdded, bus.CredentialStatusChanged:
		return "credentials", true
	case bus.PolicyChanged:
		return "policies", true
	case bus.AuditAppended:
		return "audit", true
	default:
		return "", false
	}
}
