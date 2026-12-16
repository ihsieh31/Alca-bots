package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol/rpc"
)

const (
	helperVersion = "m1"

	// memberNamePattern 是 helper 接受的成員短名稱；OS 帳號一律由 helper 加上 alca- 前綴。
	memberNamePatternText = `^[a-z][a-z0-9-]{0,23}$`
	helperConnTimeout     = 30 * time.Second
)

var memberNamePattern = regexp.MustCompile(memberNamePatternText)

// HelperOps 是 alca-helper 實際執行的作業系統操作；測試以替身注入，不建立真帳號。
type HelperOps interface {
	CreateUser(context.Context, string) (UnixUser, error)
	DisableUser(context.Context, string) error
	EnsureWorker(context.Context, string) error
	StopWorker(context.Context, string) error
	SetACL(context.Context, string, ACL) error
}

type helperUserParams struct {
	Name string `json:"name"`
}

type helperACLParams struct {
	Path    string   `json:"path"`
	Entries []string `json:"entries"`
}

type helperPingResult struct {
	Version string `json:"version"`
}

type helperCreateUserResult struct {
	UID  uint32 `json:"uid"`
	Home string `json:"home"`
}

type helperEnsureWorkerResult struct {
	PID int `json:"pid"`
}

// HandleHelper 是 alca-helper 的純 RPC 分派：先驗對端 uid，再依白名單呼叫 ops。
// 任何未列出的方法都不會呼叫 ops；user.delete 在 M1 固定回 not_available。
func HandleHelper(ctx context.Context, peer Peer, serviceUID uint32, ops HelperOps, req rpc.Request) rpc.Response {
	if ctx == nil {
		ctx = context.Background()
	}
	if serviceUID == 0 {
		return errorResponse(req.ID, internalError())
	}
	if peer.UID != serviceUID {
		return errorResponse(req.ID, forbiddenError())
	}
	if ops == nil {
		return errorResponse(req.ID, internalError())
	}

	switch rpc.Method(req.Method) {
	case rpc.MethodPing:
		return resultResponse(req.ID, helperPingResult{Version: helperVersion})

	case rpc.MethodUserCreate:
		params, err := decodeHelperParams[helperUserParams](req.Params)
		if err != nil {
			return errorResponse(req.ID, invalidFieldError("params"))
		}
		if err := validateMemberName(params.Name); err != nil {
			return errorResponse(req.ID, err)
		}
		user, err := ops.CreateUser(ctx, params.Name)
		if err != nil {
			return errorResponse(req.ID, err)
		}
		return resultResponse(req.ID, helperCreateUserResult{UID: user.UID, Home: user.Home})

	case rpc.MethodUserDisable:
		params, err := decodeHelperParams[helperUserParams](req.Params)
		if err != nil {
			return errorResponse(req.ID, invalidFieldError("params"))
		}
		if err := validateMemberName(params.Name); err != nil {
			return errorResponse(req.ID, err)
		}
		// 先停 worker，再鎖帳號並卸載服務設定；保留家目錄。
		if err := ops.StopWorker(ctx, params.Name); err != nil {
			return errorResponse(req.ID, err)
		}
		if err := ops.DisableUser(ctx, params.Name); err != nil {
			return errorResponse(req.ID, err)
		}
		return okResponse(req.ID)

	case rpc.MethodUserDelete:
		return errorResponse(req.ID, notAvailableError())

	case rpc.MethodACLSet:
		params, err := decodeHelperParams[helperACLParams](req.Params)
		if err != nil {
			return errorResponse(req.ID, invalidFieldError("params"))
		}
		if err := validateACLPathSyntax(params.Path); err != nil {
			return errorResponse(req.ID, err)
		}
		if err := validateACLEntries(params.Entries); err != nil {
			return errorResponse(req.ID, err)
		}
		if err := ops.SetACL(ctx, params.Path, ACL{Entries: params.Entries}); err != nil {
			return errorResponse(req.ID, err)
		}
		return okResponse(req.ID)

	case rpc.MethodWorkerEnsure:
		params, err := decodeHelperParams[helperUserParams](req.Params)
		if err != nil {
			return errorResponse(req.ID, invalidFieldError("params"))
		}
		if err := validateMemberName(params.Name); err != nil {
			return errorResponse(req.ID, err)
		}
		if err := ops.EnsureWorker(ctx, params.Name); err != nil {
			return errorResponse(req.ID, err)
		}
		return resultResponse(req.ID, helperEnsureWorkerResult{})

	case rpc.MethodWorkerStop:
		params, err := decodeHelperParams[helperUserParams](req.Params)
		if err != nil {
			return errorResponse(req.ID, invalidFieldError("params"))
		}
		if err := validateMemberName(params.Name); err != nil {
			return errorResponse(req.ID, err)
		}
		if err := ops.StopWorker(ctx, params.Name); err != nil {
			return errorResponse(req.ID, err)
		}
		return okResponse(req.ID)

	default:
		return errorResponse(req.ID, unknownMethodError())
	}
}

// ServeHelper 在已建立的 unix listener 上服務 alca-helper RPC，直到 context 取消或 listener 關閉。
// root 是 ALCA_DATA 根目錄；只會處理 HandleHelper 白名單內的方法。
func ServeHelper(ctx context.Context, listener *net.UnixListener, serviceUID uint32, root string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if listener == nil {
		return errors.New("host: ServeHelper 需要非空的 listener")
	}
	if root == "" {
		return errors.New("host: ServeHelper 需要資料根目錄")
	}
	if !filepath.IsAbs(root) {
		return errors.New("host: ServeHelper 的資料根目錄必須是絕對路徑")
	}

	ops := newHelperOps(root, serviceUID)
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		select {
		case <-ctx.Done():
			_ = listener.Close()
		case <-stop:
		}
	}()

	var wg sync.WaitGroup
	defer wg.Wait()

	for {
		conn, err := listener.AcceptUnix()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return fmt.Errorf("host: helper 接受連線: %w", err)
		}
		wg.Add(1)
		go func(c *net.UnixConn) {
			defer wg.Done()
			serveHelperConn(ctx, c, serviceUID, ops)
		}(conn)
	}
}

func serveHelperConn(ctx context.Context, conn *net.UnixConn, serviceUID uint32, ops HelperOps) {
	defer conn.Close()
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-done:
		}
	}()
	peer, err := PeerIdentity(conn)
	if err != nil {
		return
	}
	for {
		if ctx.Err() != nil {
			return
		}
		_ = conn.SetReadDeadline(time.Now().Add(helperConnTimeout))
		var req rpc.Request
		if err := ReadFrame(conn, &req); err != nil {
			return
		}
		resp := HandleHelper(ctx, peer, serviceUID, ops, req)
		_ = conn.SetWriteDeadline(time.Now().Add(helperConnTimeout))
		if err := WriteFrame(conn, resp); err != nil {
			return
		}
	}
}

func decodeHelperParams[T any](raw json.RawMessage) (T, error) {
	var zero T
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return zero, errors.New("缺少 params")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	var out T
	if err := dec.Decode(&out); err != nil {
		return zero, err
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return zero, errors.New("params 有多餘內容")
	}
	return out, nil
}

func validateMemberName(name string) error {
	if !memberNamePattern.MatchString(name) {
		return invalidFieldError("name")
	}
	return nil
}

func unixUserName(name string) string {
	return "alca-" + name
}

func validateACLPathSyntax(path string) error {
	if path == "" || strings.ContainsRune(path, 0) || !filepath.IsAbs(path) {
		return invalidFieldError("path")
	}
	for _, part := range strings.Split(filepath.ToSlash(path), "/") {
		if part == ".." {
			return invalidFieldError("path")
		}
	}
	return nil
}

func validateACLEntries(entries []string) error {
	for _, entry := range entries {
		if entry == "" || strings.TrimSpace(entry) != entry || strings.HasPrefix(entry, "-") || strings.ContainsAny(entry, "\x00\r\n") {
			return invalidFieldError("entries")
		}
	}
	return nil
}

func okResponse(id string) rpc.Response {
	return rpc.Response{ID: id}
}

func resultResponse(id string, value any) rpc.Response {
	raw, err := json.Marshal(value)
	if err != nil {
		return errorResponse(id, internalError())
	}
	return rpc.Response{ID: id, Result: raw}
}

func errorResponse(id string, err error) rpc.Response {
	return rpc.Response{ID: id, Error: toProtocolError(err)}
}

func toProtocolError(err error) *protocol.Error {
	var pe *protocol.Error
	if errors.As(err, &pe) && pe != nil {
		return pe
	}
	// 內部原因不進 RPC 回應。
	return internalError()
}

func invalidFieldError(field string) *protocol.Error {
	return &protocol.Error{
		Code:       "invalid_request",
		MessageKey: "errors.invalid_request",
		Detail:     map[string]string{"field": field},
	}
}

func forbiddenError() *protocol.Error {
	return &protocol.Error{Code: "forbidden", MessageKey: "errors.forbidden"}
}

func notAvailableError() *protocol.Error {
	return &protocol.Error{Code: "not_available", MessageKey: "errors.not_available"}
}

func unknownMethodError() *protocol.Error {
	return &protocol.Error{Code: "unknown_method", MessageKey: "errors.unknown_method"}
}

func internalError() *protocol.Error {
	return &protocol.Error{Code: "internal", MessageKey: "errors.internal"}
}
