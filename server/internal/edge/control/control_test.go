package control_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/edge/control"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/host"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol/rpc"
)

const testAdminGID = uint32(80)

type fakeDirectory struct {
	owner       protocol.User
	ownerErr    error
	created     protocol.User
	createErr   error
	createCalls int
	ownerCalls  int
}

func (d *fakeDirectory) CreateOwner(_ context.Context, spec protocol.UserSpec) (protocol.User, error) {
	d.createCalls++
	if d.createErr != nil {
		return protocol.User{}, d.createErr
	}
	return d.created, nil
}

func (d *fakeDirectory) Owner(_ context.Context) (protocol.User, error) {
	d.ownerCalls++
	if d.ownerErr != nil {
		return protocol.User{}, d.ownerErr
	}
	return d.owner, nil
}

func (d *fakeDirectory) GetUser(context.Context, string) (protocol.User, error) {
	return d.owner, nil
}

type issueCall struct {
	principal protocol.Principal
	userID    string
	purpose   string
}

type fakeSessions struct {
	invite  protocol.Invite
	calls   []issueCall
	callErr error
}

func (s *fakeSessions) IssuePairCode(_ context.Context, principal protocol.Principal, userID, purpose string) (protocol.Invite, error) {
	s.calls = append(s.calls, issueCall{principal: principal, userID: userID, purpose: purpose})
	if s.callErr != nil {
		return protocol.Invite{}, s.callErr
	}
	return s.invite, nil
}

type fakeHealth struct {
	health protocol.Health
	err    error
}

func (h *fakeHealth) Health(context.Context) (protocol.Health, error) {
	return h.health, h.err
}

func userNotFound() error {
	return &protocol.Error{Code: "not_found", MessageKey: "errors.not_found"}
}

func ownerExists() error {
	return errors.New("擁有者已存在")
}

func newServer(directory control.Directory, sessions control.Sessions, health control.HealthSource) *control.Server {
	return control.New(directory, sessions, health, testAdminGID)
}

func request(id, method string, params any) rpc.Request {
	req := rpc.Request{ID: id, Method: method}
	if params != nil {
		raw, err := json.Marshal(params)
		if err != nil {
			panic(err)
		}
		req.Params = raw
	}
	return req
}

func handle(s *control.Server, peer host.Peer, req rpc.Request) rpc.Response {
	return s.HandleRequestForPeer(context.Background(), peer, req)
}

func decodeResult(t *testing.T, resp rpc.Response, out any) {
	t.Helper()
	if resp.Error != nil {
		t.Fatalf("回應含錯誤: %+v", resp.Error)
	}
	if err := json.Unmarshal(resp.Result, out); err != nil {
		t.Fatalf("解析 result: %v", err)
	}
}

type bootstrapResultFields struct {
	UserID     string `json:"user_id"`
	InviteCode string `json:"invite_code"`
	ExpiresAt  string `json:"expires_at"`
}

type statusResultFields struct {
	TailnetServing bool `json:"tailnet_serving"`
	OwnerCreated   bool `json:"owner_created"`
}

func TestControlRejectsNonAdminPeer(t *testing.T) {
	directory := &fakeDirectory{ownerErr: userNotFound()}
	sessions := &fakeSessions{}
	server := newServer(directory, sessions, &fakeHealth{})
	probe := request("req_1", "health", nil)

	peers := []host.Peer{
		{UID: 1000, GID: 20, Groups: []uint32{20}},
		{UID: 1000, GID: testAdminGID, Groups: []uint32{20}},
		{UID: 1000, GID: 20, Groups: []uint32{}},
	}
	for _, peer := range peers {
		resp := handle(server, peer, probe)
		if resp.Error == nil || resp.Error.Code != "unauthorized" {
			t.Fatalf("peer %+v 應被拒絕，實際 %+v", peer, resp)
		}
	}
	if len(sessions.calls) != 0 || directory.ownerCalls != 0 {
		t.Fatalf("未授權 peer 不應呼叫後端依賴")
	}

	admin := host.Peer{UID: 1000, GID: 20, Groups: []uint32{20, testAdminGID}}
	resp := handle(server, admin, probe)
	if resp.Error != nil {
		t.Fatalf("admin 群組應可呼叫 health，實際 %+v", resp.Error)
	}
}

func TestBootstrapOwnerOnceAndRetryInvite(t *testing.T) {
	created := protocol.User{ID: "usr_owner", Role: "owner"}
	existing := protocol.User{ID: "usr_existing", Role: "owner"}
	invite := protocol.Invite{Code: "123456", ExpiresAt: time.Date(2026, 12, 17, 2, 0, 0, 0, time.UTC)}
	directory := &fakeDirectory{created: created, owner: created, ownerErr: userNotFound()}
	sessions := &fakeSessions{invite: invite}
	server := newServer(directory, sessions, &fakeHealth{})
	admin := host.Peer{UID: 1000, GID: 20, Groups: []uint32{testAdminGID}}
	params := map[string]string{"name": "owner", "display_name": "擁有者"}
	req := request("req_create", "bootstrap.create_owner", params)

	resp := handle(server, admin, req)
	var first bootstrapResultFields
	decodeResult(t, resp, &first)
	if first.UserID != created.ID || first.InviteCode != invite.Code || first.ExpiresAt != invite.ExpiresAt.Format(time.RFC3339Nano) {
		t.Fatalf("首次 bootstrap 結果 = %+v", first)
	}
	if directory.createCalls != 1 || len(sessions.calls) != 1 {
		t.Fatalf("首次 bootstrap 呼叫次數 = create:%d invite:%d", directory.createCalls, len(sessions.calls))
	}
	wantPrincipal := protocol.Principal{UserID: "svc_control", Role: "service", Capabilities: []string{"admin.manage", "admin.roles"}}
	if call := sessions.calls[0]; !reflect.DeepEqual(call.principal, wantPrincipal) || call.userID != created.ID || call.purpose != "invite" {
		t.Fatalf("首次 invite 呼叫 = %+v", call)
	}

	directory.createErr = ownerExists()
	directory.owner = existing
	directory.ownerErr = nil
	resp = handle(server, admin, req)
	var retry bootstrapResultFields
	decodeResult(t, resp, &retry)
	if retry.UserID != existing.ID || retry.InviteCode != invite.Code {
		t.Fatalf("重送 bootstrap 結果 = %+v", retry)
	}
	if directory.createCalls != 2 || len(sessions.calls) != 2 {
		t.Fatalf("重送 bootstrap 呼叫次數 = create:%d invite:%d", directory.createCalls, len(sessions.calls))
	}
	if call := sessions.calls[1]; call.userID != existing.ID || call.purpose != "invite" {
		t.Fatalf("重送 invite 呼叫 = %+v", call)
	}
}

func TestHealthReportsM1Scope(t *testing.T) {
	health := protocol.Health{
		State:  "ok",
		Helper: "ok",
		Engine: "ok",
	}
	server := newServer(&fakeDirectory{}, &fakeSessions{}, &fakeHealth{health: health})
	admin := host.Peer{UID: 1000, GID: 20, Groups: []uint32{testAdminGID}}

	t.Setenv("ALCA_TAILNET_SERVING", "")
	resp := handle(server, admin, request("req_1", "health", nil))
	var got protocol.Health
	decodeResult(t, resp, &got)
	want := health
	want.Tailnet = "not_available"
	want.Sessiond = "not_available"
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("M1 健康 = %+v，預期 %+v", got, want)
	}

	t.Setenv("ALCA_TAILNET_SERVING", "1")
	resp = handle(server, admin, request("req_2", "health", nil))
	decodeResult(t, resp, &got)
	if got.Tailnet != "ok" || got.Sessiond != "not_available" {
		t.Fatalf("Tailscale Serve 就緒健康 = %+v", got)
	}

	directory := &fakeDirectory{owner: protocol.User{ID: "usr_owner"}}
	statusServer := newServer(directory, &fakeSessions{}, &fakeHealth{})
	resp = handle(statusServer, admin, request("req_3", "bootstrap.status", nil))
	var status statusResultFields
	decodeResult(t, resp, &status)
	if !status.OwnerCreated || !status.TailnetServing {
		t.Fatalf("bootstrap.status = %+v", status)
	}
}

func TestFutureMethodNotAvailable(t *testing.T) {
	server := newServer(&fakeDirectory{}, &fakeSessions{}, &fakeHealth{})
	admin := host.Peer{UID: 1000, GID: 20, Groups: []uint32{testAdminGID}}
	methods := []string{
		"bootstrap.tailnet_login",
		"metrics",
		"logs.tail",
		"backup.now",
		"upgrade.prepare",
		"config.get",
	}
	for _, method := range methods {
		resp := handle(server, admin, request("req_future", method, nil))
		if resp.Error == nil || resp.Error.Code != "not_available" {
			t.Fatalf("%s 應回 not_available，實際 %+v", method, resp)
		}
	}
	resp := handle(server, admin, request("req_unknown", "does.not.exist", nil))
	if resp.Error == nil || resp.Error.Code != "unknown_method" {
		t.Fatalf("未知方法應回 unknown_method，實際 %+v", resp)
	}
}

func TestCallRoundTrip(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "control.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			t.Skipf("目前環境不允許建立 unix socket: %v", err)
		}
		t.Fatalf("ListenUnix: %v", err)
	}
	defer listener.Close()

	server := newServer(&fakeDirectory{}, &fakeSessions{}, &fakeHealth{health: protocol.Health{State: "ok"}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	serveErr := make(chan error, 1)
	go func() {
		serveErr <- server.ServeWithPeerIdentity(ctx, listener, fakePeerIdentity(host.Peer{
			UID: 1000, GID: 20, Groups: []uint32{testAdminGID},
		}))
	}()

	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(socket); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("control listener 未在期限內建立 socket")
		}
		time.Sleep(5 * time.Millisecond)
	}

	raw, err := control.Call(ctx, socket, "health", nil)
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	var got protocol.Health
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("解析 Call result: %v", err)
	}
	if got.State != "ok" || got.Sessiond != "not_available" {
		t.Fatalf("Call health = %+v", got)
	}

	cancel()
	select {
	case err := <-serveErr:
		if err != nil {
			t.Fatalf("Serve: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Serve 未在 context 取消後結束")
	}
}

func fakePeerIdentity(peer host.Peer) func(*net.UnixConn) (host.Peer, error) {
	return func(*net.UnixConn) (host.Peer, error) {
		return peer, nil
	}
}
