// Package control 提供本機 admin 與服務帳號使用的 control socket。
package control

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/host"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol/rpc"
)

const (
	controlRequestTimeout  = 15 * time.Second
	controlMaxParamsLength = 64 << 10

	methodBootstrapStatus  = "bootstrap.status"
	methodBootstrapCreate  = "bootstrap.create_owner"
	methodBootstrapTailnet = "bootstrap.tailnet_login"
	methodHealth           = "health"
	methodMetrics          = "metrics"
	methodLogsTail         = "logs.tail"
	methodBackupNow        = "backup.now"
	methodBackupList       = "backup.list"
	methodBackupRestore    = "backup.restore"
	methodUpgradePrepare   = "upgrade.prepare"
	methodUpgradeCommit    = "upgrade.commit"
	methodConfigGet        = "config.get"
	methodConfigSet        = "config.set"

	controlOwnerClientID = "control-owner"
	controlServiceUserID = "svc_control"
	controlInvitePurpose = "invite"
	tailnetServingEnv    = "ALCA_TAILNET_SERVING"
	statusNotAvailable   = "not_available"
	statusOK             = "ok"
)

// Directory 是 control bootstrap 所需的 identity 窄介面。
type Directory interface {
	CreateOwner(context.Context, protocol.UserSpec) (protocol.User, error)
	Owner(context.Context) (protocol.User, error)
	GetUser(context.Context, string) (protocol.User, error)
}

// Sessions 是 control 開通碼所需的 identity 窄介面。
type Sessions interface {
	IssuePairCode(context.Context, protocol.Principal, string, string) (protocol.Invite, error)
}

// HealthSource 由組裝層提供目前服務的健康狀態。
type HealthSource interface {
	Health(context.Context) (protocol.Health, error)
}

// Server 持有 control 的依賴與對端授權設定。
type Server struct {
	directory Directory
	sessions  Sessions
	health    HealthSource
	adminGID  uint32
}

// New 建立 control server；adminGID 是 host 的管理員群組。
func New(d Directory, s Sessions, health HealthSource, adminGID uint32) *Server {
	return &Server{directory: d, sessions: s, health: health, adminGID: adminGID}
}

type listener interface {
	AcceptUnix() (*net.UnixConn, error)
	Close() error
}

// Serve 在 Unix listener 上提供 control RPC；只接受 admin 群組對端。
func (s *Server) Serve(ctx context.Context, listener *net.UnixListener) error {
	return s.serve(ctx, listener, host.PeerIdentity)
}

// ServeWithPeerIdentity 供無法取得真 Unix 憑證的測試注入對端身分。
func (s *Server) ServeWithPeerIdentity(ctx context.Context, listener *net.UnixListener, peerIdentity func(*net.UnixConn) (host.Peer, error)) error {
	return s.serve(ctx, listener, peerIdentity)
}

func (s *Server) serve(ctx context.Context, ln listener, peerIdentity func(*net.UnixConn) (host.Peer, error)) error {
	if ln == nil {
		return errors.New("control: Serve 需要非空的 listener")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if peerIdentity == nil {
		peerIdentity = host.PeerIdentity
	}

	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = ln.Close()
		case <-done:
		}
	}()

	var waitGroup sync.WaitGroup
	defer waitGroup.Wait()
	for {
		conn, err := ln.AcceptUnix()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return fmt.Errorf("control: 接受連線: %w", err)
		}
		waitGroup.Add(1)
		go func() {
			defer waitGroup.Done()
			s.serveConn(ctx, conn, peerIdentity)
		}()
	}
}

func (s *Server) serveConn(ctx context.Context, conn *net.UnixConn, peerIdentity func(*net.UnixConn) (host.Peer, error)) {
	defer conn.Close()

	peer, err := peerIdentity(conn)
	if err != nil || !isAdminPeer(peer, s.adminGID) {
		return
	}

	finish := make(chan struct{})
	defer close(finish)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-finish:
		}
	}()

	for {
		_ = conn.SetReadDeadline(time.Now().Add(controlRequestTimeout))
		var req rpc.Request
		if err := host.ReadFrame(conn, &req); err != nil {
			return
		}
		resp := s.HandleRequest(ctx, req)
		_ = conn.SetWriteDeadline(time.Now().Add(controlRequestTimeout))
		if err := host.WriteFrame(conn, resp); err != nil {
			return
		}
	}
}

func isAdminPeer(peer host.Peer, adminGID uint32) bool {
	if peer.UID == 0 || adminGID == 0 {
		return false
	}
	for _, group := range peer.Groups {
		if group == adminGID {
			return true
		}
	}
	return false
}

// Call 以 control client 身分呼叫一個方法，回傳已編碼的 result。
func Call(ctx context.Context, socket, method string, params json.RawMessage) (json.RawMessage, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(socket) == "" || strings.TrimSpace(method) == "" {
		return nil, invalidParamsError("socket/method")
	}
	if len(params) > controlMaxParamsLength {
		return nil, invalidParamsError("params")
	}
	dialer := net.Dialer{Timeout: controlRequestTimeout}
	conn, err := dialer.DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, controlUnavailable()
	}
	defer conn.Close()

	req := rpc.Request{ID: "control_1", Method: method}
	if len(bytes.TrimSpace(params)) > 0 {
		req.Params = params
	}
	_ = conn.SetWriteDeadline(time.Now().Add(controlRequestTimeout))
	if err := host.WriteFrame(conn, req); err != nil {
		return nil, controlUnavailable()
	}
	_ = conn.SetWriteDeadline(time.Time{})

	type response struct {
		resp rpc.Response
		err  error
	}
	resultCh := make(chan response, 1)
	go func() {
		_ = conn.SetReadDeadline(time.Now().Add(controlRequestTimeout))
		var resp rpc.Response
		if err := host.ReadFrame(conn, &resp); err != nil {
			resultCh <- response{err: err}
			return
		}
		resultCh <- response{resp: resp}
	}()
	select {
	case result := <-resultCh:
		if result.err != nil {
			return nil, controlUnavailable()
		}
		if result.resp.Error != nil {
			return nil, result.resp.Error
		}
		return append(json.RawMessage(nil), result.resp.Result...), nil
	case <-ctx.Done():
		_ = conn.Close()
		return nil, ctx.Err()
	}
}

// HandleRequestForPeer 供測試直接分派已取得的對端身分，不經過 socket 憑證。
func (s *Server) HandleRequestForPeer(ctx context.Context, peer host.Peer, req rpc.Request) rpc.Response {
	if !isAdminPeer(peer, s.adminGID) {
		return rpc.Response{ID: req.ID, Error: &protocol.Error{Code: "unauthorized", MessageKey: "errors.unauthorized"}}
	}
	return s.HandleRequest(ctx, req)
}

// HandleRequest 分派已授權的 control 方法；peer 授權由 Serve 或測試替身負責。
func (s *Server) HandleRequest(ctx context.Context, req rpc.Request) rpc.Response {
	if ctx == nil {
		ctx = context.Background()
	}
	switch req.Method {
	case methodBootstrapStatus:
		status, err := s.bootstrapStatus(ctx)
		return resultOrError(req.ID, status, err)
	case methodBootstrapCreate:
		result, err := s.createOwner(ctx, req.Params)
		return resultOrError(req.ID, result, err)
	case methodHealth:
		health, err := s.healthStatus(ctx)
		return resultOrError(req.ID, health, err)
	case methodBootstrapTailnet, methodMetrics, methodLogsTail,
		methodBackupNow, methodBackupList, methodBackupRestore,
		methodUpgradePrepare, methodUpgradeCommit, methodConfigGet, methodConfigSet:
		return rpc.Response{ID: req.ID, Error: &protocol.Error{Code: statusNotAvailable, MessageKey: "errors.not_available"}}
	default:
		return rpc.Response{ID: req.ID, Error: &protocol.Error{Code: "unknown_method", MessageKey: "errors.unknown_method"}}
	}
}

type bootstrapStatusResult struct {
	TailnetServing bool `json:"tailnet_serving"`
	OwnerCreated   bool `json:"owner_created"`
}

func (s *Server) bootstrapStatus(ctx context.Context) (bootstrapStatusResult, error) {
	result := bootstrapStatusResult{TailnetServing: tailnetServing()}
	if _, err := s.directory.Owner(ctx); err == nil {
		result.OwnerCreated = true
	} else if !errors.Is(err, errOwnerNotFound()) {
		return bootstrapStatusResult{}, err
	}
	return result, nil
}

func errOwnerNotFound() error {
	return &protocol.Error{Code: "not_found", MessageKey: "errors.not_found"}
}

type createOwnerParams struct {
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
}

type createOwnerResult struct {
	UserID     string    `json:"user_id"`
	InviteCode string    `json:"invite_code"`
	ExpiresAt  time.Time `json:"expires_at"`
}

func (s *Server) createOwner(ctx context.Context, raw json.RawMessage) (createOwnerResult, error) {
	var params createOwnerParams
	if err := decodeParams(raw, &params); err != nil {
		return createOwnerResult{}, err
	}
	if err := validateCreateOwner(params); err != nil {
		return createOwnerResult{}, err
	}

	spec := protocol.UserSpec{
		ClientID:    controlOwnerClientID,
		Name:        params.Name,
		DisplayName: params.DisplayName,
		Role:        "owner",
	}
	user, err := s.directory.CreateOwner(ctx, spec)
	if err == nil {
		return s.issueOwnerInvite(ctx, user.ID)
	}
	if !hasOwnerExists(err) {
		return createOwnerResult{}, err
	}
	existing, getErr := s.directory.Owner(ctx)
	if getErr != nil {
		return createOwnerResult{}, getErr
	}
	return s.issueOwnerInvite(ctx, existing.ID)
}

func (s *Server) issueOwnerInvite(ctx context.Context, userID string) (createOwnerResult, error) {
	invite, err := s.sessions.IssuePairCode(ctx, servicePrincipal(), userID, controlInvitePurpose)
	if err != nil {
		return createOwnerResult{}, err
	}
	return createOwnerResult{UserID: userID, InviteCode: invite.Code, ExpiresAt: invite.ExpiresAt}, nil
}

func validateCreateOwner(params createOwnerParams) error {
	if strings.TrimSpace(params.Name) == "" || strings.TrimSpace(params.DisplayName) == "" {
		return invalidParamsError("name/display_name")
	}
	return nil
}

func decodeParams(raw json.RawMessage, out any) error {
	if len(bytes.TrimSpace(raw)) == 0 {
		return invalidParamsError("params")
	}
	if len(raw) > controlMaxParamsLength {
		return invalidParamsError("params")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(out); err != nil {
		return invalidParamsError("params")
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return invalidParamsError("params")
	}
	return nil
}

func servicePrincipal() protocol.Principal {
	return protocol.Principal{
		UserID:       controlServiceUserID,
		Role:         "service",
		Capabilities: []string{"admin.manage", "admin.roles"},
	}
}

func hasOwnerExists(err error) bool {
	return err != nil && strings.Contains(err.Error(), "擁有者已存在")
}

func (s *Server) healthStatus(ctx context.Context) (protocol.Health, error) {
	if s.health == nil {
		return protocol.Health{}, controlUnavailable()
	}
	health, err := s.health.Health(ctx)
	if err != nil {
		return protocol.Health{}, err
	}
	health.Tailnet = statusNotAvailable
	if tailnetServing() {
		health.Tailnet = statusOK
	}
	health.Sessiond = statusNotAvailable
	return health, nil
}

func tailnetServing() bool {
	return os.Getenv(tailnetServingEnv) != ""
}

func invalidParamsError(field string) error {
	return &protocol.Error{
		Code:       "invalid_request",
		MessageKey: "errors.invalid_request",
		Detail:     map[string]string{"field": field},
	}
}

func controlUnavailable() error {
	return &protocol.Error{Code: "unavailable", MessageKey: "errors.control_unavailable"}
}

func resultOrError(id string, result any, err error) rpc.Response {
	if err != nil {
		return rpc.Response{ID: id, Error: toProtocolError(err)}
	}
	raw, marshalErr := json.Marshal(result)
	if marshalErr != nil {
		return rpc.Response{ID: id, Error: &protocol.Error{Code: "internal", MessageKey: "errors.internal"}}
	}
	return rpc.Response{ID: id, Result: raw}
}

func toProtocolError(err error) *protocol.Error {
	var protocolError *protocol.Error
	if errors.As(err, &protocolError) && protocolError != nil {
		return protocolError
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return controlUnavailable().(*protocol.Error)
	}
	return &protocol.Error{Code: "internal", MessageKey: "errors.internal"}
}
