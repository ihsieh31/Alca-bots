package host_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/host"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol/rpc"
)

type aclCall struct {
	path string
	acl  host.ACL
}

type fakeHelperOps struct {
	mu       sync.Mutex
	events   []string
	users    map[string]host.UnixUser
	disabled map[string]bool
	acls     []aclCall
	nextUID  uint32
	failErr  error
	homes    map[string]string
}

func newFakeOps() *fakeHelperOps {
	return &fakeHelperOps{
		users:    map[string]host.UnixUser{},
		disabled: map[string]bool{},
		nextUID:  700,
		homes:    map[string]string{},
	}
}

func (f *fakeHelperOps) record(event string) {
	f.events = append(f.events, event)
}

func (f *fakeHelperOps) CreateUser(_ context.Context, name string) (host.UnixUser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("create:" + name)
	if f.failErr != nil {
		return host.UnixUser{}, f.failErr
	}
	if user, ok := f.users[name]; ok {
		return user, nil
	}
	home := f.homes[name]
	if home == "" {
		home = "/data/homes/" + name
	}
	user := host.UnixUser{Name: "alca-" + name, Home: home, UID: f.nextUID}
	f.nextUID++
	f.users[name] = user
	return user, nil
}

func (f *fakeHelperOps) DisableUser(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("disable:" + name)
	if f.failErr != nil {
		return f.failErr
	}
	f.disabled[name] = true
	return nil
}

func (f *fakeHelperOps) EnsureWorker(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("ensure:" + name)
	return f.failErr
}

func (f *fakeHelperOps) StopWorker(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("stop:" + name)
	return f.failErr
}

func (f *fakeHelperOps) SetACL(_ context.Context, path string, acl host.ACL) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record("acl:" + path)
	if f.failErr != nil {
		return f.failErr
	}
	f.acls = append(f.acls, aclCall{path: path, acl: acl})
	return nil
}

func (f *fakeHelperOps) snapshotEvents() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.events...)
}

func (f *fakeHelperOps) setFailErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failErr = err
}

func mustParams(t *testing.T, value any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("Marshal params: %v", err)
	}
	return raw
}

func TestHelperRejectsForeignUID(t *testing.T) {
	const serviceUID = uint32(501)
	ctx := context.Background()
	ops := newFakeOps()

	ping := rpc.Request{ID: "req_ping", Method: string(rpc.MethodPing)}
	resp := host.HandleHelper(ctx, host.Peer{UID: 1000}, serviceUID, ops, ping)
	if resp.ID != ping.ID {
		t.Fatalf("回應 ID = %q，預期 %q", resp.ID, ping.ID)
	}
	if resp.Error == nil || resp.Error.Code != "forbidden" {
		t.Fatalf("外來 uid 應回 forbidden，實際 %+v", resp.Error)
	}

	create := rpc.Request{
		ID:     "req_create",
		Method: string(rpc.MethodUserCreate),
		Params: mustParams(t, map[string]string{"name": "alice"}),
	}
	resp = host.HandleHelper(ctx, host.Peer{UID: 0}, serviceUID, ops, create)
	if resp.Error == nil || resp.Error.Code != "forbidden" {
		t.Fatalf("uid 0 應回 forbidden，實際 %+v", resp.Error)
	}
	if events := ops.snapshotEvents(); len(events) != 0 {
		t.Fatalf("外來 uid 不應呼叫 ops: %v", events)
	}

	resp = host.HandleHelper(ctx, host.Peer{UID: 0}, 0, ops, ping)
	if resp.Error == nil {
		t.Fatal("serviceUID 為 0 時不應接受任何請求")
	}
	if events := ops.snapshotEvents(); len(events) != 0 {
		t.Fatalf("serviceUID 為 0 時不應呼叫 ops: %v", events)
	}

	resp = host.HandleHelper(ctx, host.Peer{UID: serviceUID, GID: 9999, Groups: []uint32{9999}}, serviceUID, ops, ping)
	if resp.Error != nil {
		t.Fatalf("_alca 的 ping 應成功，實際 %+v", resp.Error)
	}
	var result struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("解析 ping 結果: %v", err)
	}
	if result.Version == "" {
		t.Fatal("ping 應回非空版本")
	}
}

func TestHelperRejectsUnsafeNameAndPath(t *testing.T) {
	const serviceUID = uint32(501)
	peer := host.Peer{UID: serviceUID}
	ctx := context.Background()

	badNames := []string{
		"",
		"Alice",
		"alice_bob",
		"1alice",
		"../alice",
		"alice/bob",
		"alice bob",
		strings.Repeat("a", 25),
		"alice\n",
		"alice\x00",
	}
	methods := []rpc.Method{
		rpc.MethodUserCreate,
		rpc.MethodUserDisable,
		rpc.MethodWorkerEnsure,
		rpc.MethodWorkerStop,
	}
	for _, name := range badNames {
		for _, method := range methods {
			ops := newFakeOps()
			req := rpc.Request{
				ID:     "req_bad_name",
				Method: string(method),
				Params: mustParams(t, map[string]string{"name": name}),
			}
			resp := host.HandleHelper(ctx, peer, serviceUID, ops, req)
			if resp.Error == nil || resp.Error.Code != "invalid_request" {
				t.Fatalf("method=%s name=%q 應回 invalid_request，實際 %+v", method, name, resp.Error)
			}
			if events := ops.snapshotEvents(); len(events) != 0 {
				t.Fatalf("method=%s name=%q 不應呼叫 ops: %v", method, name, events)
			}
		}
	}

	validNames := []string{"a", "alice-9", "a" + strings.Repeat("b", 23)}
	for _, name := range validNames {
		ops := newFakeOps()
		req := rpc.Request{
			ID:     "req_ok_name",
			Method: string(rpc.MethodUserCreate),
			Params: mustParams(t, map[string]string{"name": name}),
		}
		resp := host.HandleHelper(ctx, peer, serviceUID, ops, req)
		if resp.Error != nil {
			t.Fatalf("name=%q 應合法，實際 %+v", name, resp.Error)
		}
	}

	badPaths := []string{
		"",
		"relative/path",
		"/data/../etc/passwd",
		"/data/a\x00b",
		"data/homes/alice",
	}
	for _, path := range badPaths {
		ops := newFakeOps()
		req := rpc.Request{
			ID:     "req_bad_path",
			Method: string(rpc.MethodACLSet),
			Params: mustParams(t, map[string]any{
				"path":    path,
				"entries": []string{"user:_alca allow read"},
			}),
		}
		resp := host.HandleHelper(ctx, peer, serviceUID, ops, req)
		if resp.Error == nil || resp.Error.Code != "invalid_request" {
			t.Fatalf("path=%q 應回 invalid_request，實際 %+v", path, resp.Error)
		}
		if len(ops.acls) != 0 {
			t.Fatalf("path=%q 不應呼叫 ops.SetACL", path)
		}
	}

	badEntries := []string{"", "-evil", "user:_alca allow read\n", "user:_alca\x00allow"}
	for _, entry := range badEntries {
		ops := newFakeOps()
		req := rpc.Request{
			ID:     "req_bad_acl",
			Method: string(rpc.MethodACLSet),
			Params: mustParams(t, map[string]any{
				"path":    "/data/homes/alice",
				"entries": []string{entry},
			}),
		}
		resp := host.HandleHelper(ctx, peer, serviceUID, ops, req)
		if resp.Error == nil || resp.Error.Code != "invalid_request" {
			t.Fatalf("entry=%q 應回 invalid_request，實際 %+v", entry, resp.Error)
		}
		if len(ops.acls) != 0 {
			t.Fatalf("entry=%q 不應呼叫 ops.SetACL", entry)
		}
	}

	ops := newFakeOps()
	req := rpc.Request{
		ID:     "req_ok_acl",
		Method: string(rpc.MethodACLSet),
		Params: mustParams(t, map[string]any{
			"path":    "/data/homes/alice/inbox/a.txt",
			"entries": []string{"user:_alca allow read", "user:alice allow read"},
		}),
	}
	resp := host.HandleHelper(ctx, peer, serviceUID, ops, req)
	if resp.Error != nil {
		t.Fatalf("合法的 acl.set 失敗: %+v", resp.Error)
	}
	if len(ops.acls) != 1 || ops.acls[0].path != "/data/homes/alice/inbox/a.txt" || len(ops.acls[0].acl.Entries) != 2 {
		t.Fatalf("acl.set 呼叫不符: %+v", ops.acls)
	}
}

func TestCreateUserRetryReturnsSameUID(t *testing.T) {
	const serviceUID = uint32(501)
	peer := host.Peer{UID: serviceUID}
	ctx := context.Background()
	ops := newFakeOps()

	params := mustParams(t, map[string]string{"name": "alice"})
	create := func(id string) (uint32, string) {
		t.Helper()
		req := rpc.Request{ID: id, Method: string(rpc.MethodUserCreate), Params: params}
		resp := host.HandleHelper(ctx, peer, serviceUID, ops, req)
		if resp.Error != nil {
			t.Fatalf("user.create 失敗: %+v", resp.Error)
		}
		var result struct {
			UID  uint32 `json:"uid"`
			Home string `json:"home"`
		}
		if err := json.Unmarshal(resp.Result, &result); err != nil {
			t.Fatalf("解析 user.create 結果: %v", err)
		}
		return result.UID, result.Home
	}

	uid1, home1 := create("req_1")
	uid2, home2 := create("req_2")
	if uid1 == 0 || home1 == "" {
		t.Fatalf("user.create 結果不完整: uid=%d home=%q", uid1, home1)
	}
	if uid1 != uid2 || home1 != home2 {
		t.Fatalf("重送 user.create 回不同結果: (%d,%q) != (%d,%q)", uid1, home1, uid2, home2)
	}
}

func TestEnsureWorkerNeverExecutesArbitraryCommand(t *testing.T) {
	const serviceUID = uint32(501)
	peer := host.Peer{UID: serviceUID}
	ctx := context.Background()

	injected := []string{
		`{"name":"alice","argv":["/bin/sh","-c","touch /tmp/alca-pwned"]}`,
		`{"name":"alice","env":{"PATH":"/tmp/evil"}}`,
		`{"name":"alice","command":"/bin/sh"}`,
		`{"name":"alice","args":["--config","/etc/passwd"]}`,
	}
	for _, raw := range injected {
		ops := newFakeOps()
		req := rpc.Request{
			ID:     "req_inject",
			Method: string(rpc.MethodWorkerEnsure),
			Params: json.RawMessage(raw),
		}
		resp := host.HandleHelper(ctx, peer, serviceUID, ops, req)
		if resp.Error == nil || resp.Error.Code != "invalid_request" {
			t.Fatalf("注入參數 %s 應被拒絕，實際 %+v", raw, resp.Error)
		}
		if events := ops.snapshotEvents(); len(events) != 0 {
			t.Fatalf("注入參數 %s 不應呼叫 ops: %v", raw, events)
		}
	}

	ops := newFakeOps()
	req := rpc.Request{
		ID:     "req_ok",
		Method: string(rpc.MethodWorkerEnsure),
		Params: json.RawMessage(`{"name":"alice"}`),
	}
	resp := host.HandleHelper(ctx, peer, serviceUID, ops, req)
	if resp.Error != nil {
		t.Fatalf("worker.ensure 失敗: %+v", resp.Error)
	}
	if events := ops.snapshotEvents(); !reflect.DeepEqual(events, []string{"ensure:alice"}) {
		t.Fatalf("worker.ensure 應只以固定短名稱呼叫一次，實際 %v", events)
	}
	var result struct {
		PID int `json:"pid"`
	}
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("解析 worker.ensure 結果: %v", err)
	}
}

func TestDisableKeepsHome(t *testing.T) {
	const serviceUID = uint32(501)
	peer := host.Peer{UID: serviceUID}
	ctx := context.Background()

	home := filepath.Join(t.TempDir(), "homes", "alice")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	ops := newFakeOps()
	ops.homes["alice"] = home

	create := rpc.Request{
		ID:     "req_create",
		Method: string(rpc.MethodUserCreate),
		Params: mustParams(t, map[string]string{"name": "alice"}),
	}
	if resp := host.HandleHelper(ctx, peer, serviceUID, ops, create); resp.Error != nil {
		t.Fatalf("user.create 失敗: %+v", resp.Error)
	}

	disable := rpc.Request{
		ID:     "req_disable",
		Method: string(rpc.MethodUserDisable),
		Params: mustParams(t, map[string]string{"name": "alice"}),
	}
	if resp := host.HandleHelper(ctx, peer, serviceUID, ops, disable); resp.Error != nil {
		t.Fatalf("user.disable 失敗: %+v", resp.Error)
	}

	want := []string{"create:alice", "stop:alice", "disable:alice"}
	if events := ops.snapshotEvents(); !reflect.DeepEqual(events, want) {
		t.Fatalf("user.disable 應先停 worker 再停用帳號，實際 %v", events)
	}
	if !ops.disabled["alice"] {
		t.Fatal("帳號應標記為停用")
	}
	if _, ok := ops.users["alice"]; !ok {
		t.Fatal("停用不應刪除使用者記錄")
	}
	info, err := os.Stat(home)
	if err != nil || !info.IsDir() {
		t.Fatalf("家目錄應保留: %v", err)
	}
}

func TestHelperUnknownAndUnavailableMethods(t *testing.T) {
	const serviceUID = uint32(501)
	peer := host.Peer{UID: serviceUID}
	ctx := context.Background()
	ops := newFakeOps()

	deleteReq := rpc.Request{
		ID:     "req_delete",
		Method: string(rpc.MethodUserDelete),
		Params: mustParams(t, map[string]string{"name": "alice"}),
	}
	resp := host.HandleHelper(ctx, peer, serviceUID, ops, deleteReq)
	if resp.Error == nil || resp.Error.Code != "not_available" {
		t.Fatalf("user.delete 應回 not_available，實際 %+v", resp.Error)
	}

	unknown := rpc.Request{ID: "req_unknown", Method: "worker.arbitrary"}
	resp = host.HandleHelper(ctx, peer, serviceUID, ops, unknown)
	if resp.Error == nil || resp.Error.Code != "unknown_method" {
		t.Fatalf("未知方法應回 unknown_method，實際 %+v", resp.Error)
	}
	if events := ops.snapshotEvents(); len(events) != 0 {
		t.Fatalf("未啟用或未知方法不應呼叫 ops: %v", events)
	}
}

func TestAccountsClientRoundTrip(t *testing.T) {
	const serviceUID = uint32(501)
	ops := newFakeOps()
	home := filepath.Join(t.TempDir(), "homes", "alice")
	ops.homes["alice"] = home
	socket := startFakeHelperServer(t, serviceUID, ops)
	accounts := host.NewAccounts(socket)
	ctx := context.Background()

	first, err := accounts.CreateUser(ctx, "alice")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	second, err := accounts.CreateUser(ctx, "alice")
	if err != nil {
		t.Fatalf("CreateUser 重送: %v", err)
	}
	if first != second {
		t.Fatalf("重送 CreateUser 回不同結果: %+v != %+v", first, second)
	}
	if first.Name != "alca-alice" || first.Home != home || first.UID == 0 {
		t.Fatalf("CreateUser 結果不符: %+v", first)
	}

	if err := accounts.EnsureWorker(ctx, "alice"); err != nil {
		t.Fatalf("EnsureWorker: %v", err)
	}
	if err := accounts.StopWorker(ctx, "alice"); err != nil {
		t.Fatalf("StopWorker: %v", err)
	}
	aclPath := filepath.Join(t.TempDir(), "inbox", "a.txt")
	if err := accounts.SetACL(ctx, aclPath, host.ACL{Entries: []string{"user:alice allow read"}}); err != nil {
		t.Fatalf("SetACL: %v", err)
	}
	if err := accounts.DisableUser(ctx, "alice"); err != nil {
		t.Fatalf("DisableUser: %v", err)
	}

	err = accounts.DeleteUser(ctx, "alice")
	var pe *protocol.Error
	if !errors.As(err, &pe) || pe.Code != "not_available" {
		t.Fatalf("DeleteUser 應回 not_available，實際 %v", err)
	}

	ops.setFailErr(&protocol.Error{Code: "conflict", MessageKey: "errors.conflict"})
	_, err = accounts.CreateUser(ctx, "bob")
	pe = nil
	if !errors.As(err, &pe) || pe.Code != "conflict" {
		t.Fatalf("helper 錯誤應原樣傳回，實際 %v", err)
	}

	if _, err := accounts.CreateUser(ctx, "Bad_Name"); err == nil {
		t.Fatal("不合法名稱應在客戶端被拒絕")
	}
}

func startFakeHelperServer(t *testing.T, serviceUID uint32, ops host.HelperOps) string {
	t.Helper()
	socket := filepath.Join(t.TempDir(), "helper.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			t.Skipf("目前執行環境不允許建立 unix socket（%v），略過 client roundtrip", err)
		}
		t.Fatalf("ListenUnix: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.AcceptUnix()
			if err != nil {
				return
			}
			go func(c *net.UnixConn) {
				defer c.Close()
				for {
					var req rpc.Request
					if err := host.ReadFrame(c, &req); err != nil {
						return
					}
					resp := host.HandleHelper(context.Background(), host.Peer{UID: serviceUID}, serviceUID, ops, req)
					if err := host.WriteFrame(c, resp); err != nil {
						return
					}
				}
			}(conn)
		}
	}()
	return socket
}
