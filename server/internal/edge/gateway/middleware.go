package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

// SessionCookieName 是 M1 同源裝置 session 的 cookie 名稱。
const SessionCookieName = "alca_session"

const (
	deviceRatePerSecond  = 20
	messageRatePerSecond = 5
	pairRatePerMinute    = 5
)

type rateClass string

const (
	rateClassDevice  rateClass = "device"
	rateClassMessage rateClass = "message"
	rateClassPair    rateClass = "pair"
)

type rateLimit struct {
	capacity  float64
	perSecond float64
}

type rateBucket struct {
	tokens float64
	last   time.Time
}

// rateLimiter 是記憶體內的 token bucket；以直接 peer 身分（裝置或來源 IP）分桶。
type rateLimiter struct {
	mu      sync.Mutex
	now     func() time.Time
	limits  map[rateClass]rateLimit
	buckets map[rateClass]map[string]*rateBucket
}

func newRateLimiter(now func() time.Time) *rateLimiter {
	if now == nil {
		now = time.Now
	}
	return &rateLimiter{
		now: now,
		limits: map[rateClass]rateLimit{
			rateClassDevice:  {capacity: deviceRatePerSecond, perSecond: deviceRatePerSecond},
			rateClassMessage: {capacity: messageRatePerSecond, perSecond: messageRatePerSecond},
			rateClassPair:    {capacity: pairRatePerMinute, perSecond: pairRatePerMinute / 60.0},
		},
		buckets: map[rateClass]map[string]*rateBucket{
			rateClassDevice:  {},
			rateClassMessage: {},
			rateClassPair:    {},
		},
	}
}

func (l *rateLimiter) allow(class rateClass, key string) (bool, time.Duration) {
	if key == "" {
		key = "unknown"
	}
	limit, ok := l.limits[class]
	if !ok {
		return true, 0
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	buckets := l.buckets[class]
	if buckets == nil {
		buckets = make(map[string]*rateBucket)
		l.buckets[class] = buckets
	}
	bucket, ok := buckets[key]
	if !ok {
		bucket = &rateBucket{tokens: limit.capacity, last: now}
		buckets[key] = bucket
	}
	if elapsed := now.Sub(bucket.last).Seconds(); elapsed > 0 {
		bucket.tokens = math.Min(limit.capacity, bucket.tokens+elapsed*limit.perSecond)
		bucket.last = now
	}
	if len(buckets) > 4096 {
		cutoff := now.Add(-10 * time.Minute)
		for k, v := range buckets {
			if v.last.Before(cutoff) {
				delete(buckets, k)
			}
		}
	}
	if bucket.tokens >= 1 {
		bucket.tokens--
		return true, 0
	}
	wait := time.Duration((1 - bucket.tokens) / limit.perSecond * float64(time.Second))
	if wait < time.Millisecond {
		wait = time.Millisecond
	}
	return false, wait
}

// SetSessionCookie 寫入 M1 的 host-only、Secure、HttpOnly、SameSite=Strict、Path=/ cookie。
func SetSessionCookie(w http.ResponseWriter, session string, expires time.Time) {
	cookie := &http.Cookie{
		Name:     SessionCookieName,
		Value:    session,
		Path:     "/",
		Secure:   true,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	}
	if !expires.IsZero() {
		cookie.Expires = expires.UTC()
	}
	http.SetCookie(w, cookie)
}

// ClearSessionCookie 以相同屬性清除裝置 session cookie。
func ClearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Path:     "/",
		Expires:  time.Unix(1, 0).UTC(),
		MaxAge:   -1,
		Secure:   true,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
}

// SessionToken 讀取請求的裝置 session cookie；M1 不從 Authorization 或其他 header 取。
func SessionToken(r *http.Request) string {
	cookie, err := r.Cookie(SessionCookieName)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(cookie.Value)
}

// ClientIP 回傳直接連線對端的 IP；忽略所有 proxy 身分 header。
func ClientIP(r *http.Request) string {
	addr := strings.TrimSpace(r.RemoteAddr)
	if addr == "" {
		return ""
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.String()
	}
	return host
}

// PairAttemptKey 以直接 peer IP 的雜湊作為配對失敗計次的鍵；不保存原始 IP。
func PairAttemptKey(r *http.Request) string {
	sum := sha256.Sum256([]byte("alca-pair-attempt:" + ClientIP(r)))
	return hex.EncodeToString(sum[:])
}

func (g *Gateway) serveAuthenticated(w http.ResponseWriter, r *http.Request, capability string, h func(http.ResponseWriter, *http.Request, protocol.Principal)) {
	if isWriteMethod(r.Method) && !g.validOrigin(r) {
		WriteError(w, &protocol.Error{Code: "invalid_request", MessageKey: "errors.invalid_origin"})
		return
	}
	token := SessionToken(r)
	if token == "" {
		WriteError(w, &protocol.Error{Code: "unauthorized", MessageKey: "errors.unauthorized"})
		return
	}
	if g.auth == nil {
		WriteError(w, &protocol.Error{Code: "unauthorized", MessageKey: "errors.unauthorized"})
		return
	}
	principal, err := g.auth.AuthenticateDevice(r.Context(), token)
	if err != nil {
		writeAuthError(w, err)
		return
	}
	if principal.UserID == "" {
		WriteError(w, &protocol.Error{Code: "unauthorized", MessageKey: "errors.unauthorized"})
		return
	}

	deviceKey := principal.DeviceID
	if deviceKey == "" {
		deviceKey = principal.UserID
	}
	if ok, retry := g.limiter.allow(rateClassDevice, deviceKey); !ok {
		writeRateLimited(w, retry)
		return
	}
	if isMessagePost(r.Method, r.URL.Path) {
		if ok, retry := g.limiter.allow(rateClassMessage, deviceKey); !ok {
			writeRateLimited(w, retry)
			return
		}
	}
	if capability != "" && !principal.Can(capability) {
		WriteError(w, &protocol.Error{Code: "forbidden", MessageKey: "errors.forbidden"})
		return
	}

	r = r.WithContext(withSessionToken(r.Context(), token))
	h(w, r, principal)
}

func (g *Gateway) validOrigin(r *http.Request) bool {
	if g.opts.PublicOrigin == "" {
		return false
	}
	origins := r.Header.Values("Origin")
	if len(origins) != 1 {
		return false
	}
	return origins[0] == g.opts.PublicOrigin
}

func isWriteMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

func isMessagePost(method, path string) bool {
	return method == http.MethodPost &&
		strings.HasPrefix(path, "/api/v1/rooms/") &&
		strings.HasSuffix(path, "/messages")
}

func writeAuthError(w http.ResponseWriter, err error) {
	var protoErr *protocol.Error
	if errors.As(err, &protoErr) && protoErr != nil && protoErr.Code != "" && protoErr.Code != "unauthorized" {
		WriteError(w, protoErr)
		return
	}
	if !errors.As(err, &protoErr) || protoErr == nil || protoErr.Code != "unauthorized" {
		slog.Warn("gateway 裝置驗證失敗", "module", "gateway", "code", "unauthorized")
	}
	WriteError(w, &protocol.Error{Code: "unauthorized", MessageKey: "errors.unauthorized"})
}

func writeRateLimited(w http.ResponseWriter, retry time.Duration) {
	seconds := int(math.Ceil(retry.Seconds()))
	if seconds < 1 {
		seconds = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(seconds))
	WriteError(w, &protocol.Error{Code: "rate_limited", MessageKey: "errors.rate_limited"})
}

// WriteJSON 寫出 JSON 回應；API 回應一律停用快取。
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// WriteError 把領域錯誤轉成 HTTP 狀態碼與固定 Error 形狀；內部原因不進回應。
func WriteError(w http.ResponseWriter, err error) {
	protoErr := &protocol.Error{Code: "internal", MessageKey: "errors.internal"}
	status := http.StatusInternalServerError
	var pe *protocol.Error
	if errors.As(err, &pe) && pe != nil {
		protoErr = pe
		status = statusForCode(pe.Code)
	}
	writeProtocolError(w, status, protoErr)
}

func writeProtocolError(w http.ResponseWriter, status int, protoErr *protocol.Error) {
	if protoErr.MessageKey == "" && protoErr.Code != "" {
		protoErr.MessageKey = "errors." + protoErr.Code
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(protocol.ErrorResponse{Error: protoErr})
}

func statusForCode(code string) int {
	switch code {
	case "unauthorized":
		return http.StatusUnauthorized
	case "invalid_request", "invalid_bot":
		return http.StatusBadRequest
	case "forbidden":
		return http.StatusForbidden
	case "not_found":
		return http.StatusNotFound
	case "conflict", "bot_name_taken", "resume_confirmation_required":
		return http.StatusConflict
	case "rate_limited":
		return http.StatusTooManyRequests
	case "not_available":
		return http.StatusNotImplemented
	case "worker_unavailable", "unavailable":
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}

type sessionContextKey struct{}

func withSessionToken(ctx context.Context, token string) context.Context {
	return context.WithValue(ctx, sessionContextKey{}, token)
}

func sessionTokenFromContext(ctx context.Context) (string, bool) {
	token, ok := ctx.Value(sessionContextKey{}).(string)
	return token, ok
}

func decodeEventPayload(raw json.RawMessage, dst any) error {
	return json.Unmarshal(raw, dst)
}
