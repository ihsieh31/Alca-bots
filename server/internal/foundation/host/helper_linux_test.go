//go:build linux && alca_m7

package host

import (
	"context"
	"errors"
	"os/user"
	"slices"
	"testing"
	"time"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol/rpc"
)

func TestLinuxWorkerCommands(t *testing.T) {
	var calls [][]string
	allowed := true
	ops := &linuxDrillOps{
		authorize: func(name string, action workerAction) error {
			if !allowed && action == startInstance {
				return notAvailableError()
			}
			return nil
		},
		run: func(ctx context.Context, path string, args ...string) error {
			deadline, ok := ctx.Deadline()
			if !ok || time.Until(deadline) > 20*time.Second {
				t.Fatal("unbounded call")
			}
			calls = append(calls, append([]string{path}, args...))
			return nil
		},
	}
	ctx := context.Background()
	request := func(uid uint32, method rpc.Method, params string) rpc.Response {
		return HandleHelper(ctx, Peer{UID: uid}, 501, ops, rpc.Request{ID: "test", Method: string(method), Params: []byte(params)})
	}
	const a = `{"name":"m7test-a"}`
	if request(999, rpc.MethodWorkerEnsure, a).Error == nil {
		t.Fatal("unexpected uid accepted")
	}
	for _, p := range []string{`{"name":"other"}`, `{"name":"--help"}`, `{"name":"m7test-a.service"}`, `{"name":"../m7test-a"}`, `{"name":"m7test-a","command":"other"}`} {
		if request(501, rpc.MethodWorkerEnsure, p).Error == nil {
			t.Fatal(p)
		}
	}
	if ops.change(ctx, "m7test-a", workerAction(99)) == nil {
		t.Fatal("invalid action")
	}
	if len(calls) != 0 {
		t.Fatal(calls)
	}
	if resp := request(501, rpc.MethodWorkerEnsure, a); resp.Error != nil {
		t.Fatal(resp.Error)
	}
	allowed = false
	if request(501, rpc.MethodWorkerEnsure, a).Error == nil {
		t.Fatal("marker required")
	}
	if resp := request(501, rpc.MethodWorkerStop, `{"name":"m7test-b"}`); resp.Error != nil {
		t.Fatal(resp.Error)
	}
	if len(calls) != 2 {
		t.Fatal(calls)
	}
	for i, want := range [][]string{
		{"/usr/bin/systemctl", "--system", "--no-ask-password", "--no-pager", "start", "alca-worker@m7test-a.service"},
		{"/usr/bin/systemctl", "--system", "--no-ask-password", "--no-pager", "stop", "alca-worker@m7test-b.service"},
	} {
		if !slices.Equal(calls[i], want) {
			t.Fatal(calls)
		}
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if !errors.Is(ops.StopWorker(canceled, "m7test-a"), context.Canceled) || len(calls) != 2 {
		t.Fatal("cancellation ignored")
	}
	ops.run = func(context.Context, string, ...string) error { return errors.New("private stderr") }
	if err := ops.StopWorker(ctx, "m7test-b"); err == nil || err.Error() == "private stderr" {
		t.Fatal("runner failure mishandled")
	}
}

func TestLinuxDrillIdentity(t *testing.T) {
	svc := &user.User{Uid: "501", Gid: "502"}
	good := user.User{Username: "alca-m7test-a", Uid: "801", Gid: "802", HomeDir: "/var/lib/alca/homes/m7test-a"}
	if err := checkDrillAccount("m7test-a", svc, &good, []string{"802"}); err != nil {
		t.Fatal(err)
	}
	if checkDrillAccount("m7test-a", svc, &good, []string{"802", "81"}) == nil {
		t.Fatal("extra groups")
	}
	for _, change := range []func(*user.User){
		func(u *user.User) { u.Uid = "0" }, func(u *user.User) { u.Uid = svc.Uid }, func(u *user.User) { u.Gid = svc.Gid }, func(u *user.User) { u.HomeDir = "/tmp/other" }, func(u *user.User) { u.Username = "alca-m7test-b" },
	} {
		account := good
		change(&account)
		if checkDrillAccount("m7test-a", svc, &account, nil) == nil {
			t.Fatal("bad identity")
		}
	}
}
