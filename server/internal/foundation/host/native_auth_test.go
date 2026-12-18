package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol/rpc"
)

func authFixture(t *testing.T, script string) *testWorkerEnv {
	t.Helper()
	if os.Getuid() == 0 {
		t.Skip("native CLI probe requires unprivileged test UID")
	}
	e := newTestWorkerEnv(t)
	e.identity.UID = uint32(os.Geteuid())
	e.serviceUID = e.identity.UID + 1
	if err := os.Mkdir(filepath.Join(e.home, ".claude"), 0700); err != nil {
		t.Fatal(err)
	}
	e.claudeBin = filepath.Join(t.TempDir(), "fixture-cli")
	const header = `#!/bin/sh
set -eu
[ "$#" = 2 ] && [ "$1" = auth ] && [ "$2" = status ] || exit 9
[ "$PWD" = "$HOME" ] && [ "$CLAUDE_CONFIG_DIR" = "$HOME/.claude" ] || exit 9
[ -z "${CLAUDE_CODE_OAUTH_TOKEN+x}${ANTHROPIC_API_KEY+x}${ANTHROPIC_AUTH_TOKEN+x}" ] || exit 9
printf 'private-fixture-diagnostic\n' >&2
`
	if err := os.WriteFile(e.claudeBin, []byte(header+script+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	return e
}

const loggedInFixture = `printf '{"loggedIn":true,"authMethod":"claude.ai","configDirectory":"%s","ignored":{"private":"fixture-only"}}\n' "$CLAUDE_CONFIG_DIR"`

func TestNativeAuthWorkerContract(t *testing.T) {
	for _, key := range []string{"CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN"} {
		t.Setenv(key, "synthetic-ignore")
	}
	for _, tc := range []struct {
		name, script string
		want         ClaudeAuthState
	}{
		{"logged-in", loggedInFixture, ClaudeLoggedIn},
		{"logged-out", `printf '{"loggedIn":false,"authMethod":"none","configDirectory":"%s"}' "$CLAUDE_CONFIG_DIR"; exit 1`, ClaudeLoggedOut},
		{"exit-disagrees", loggedInFixture + "; exit 1", ClaudeUnverified},
		{"masked-error", `echo private-fixture-diagnostic; exit 42`, ClaudeUnverified},
		{"wrong-context", `echo '{"authMethod":"claude.ai","configDirectory":"/elsewhere"}'`, ClaudeUnverified},
		{"malformed", `echo '{"authMethod":'`, ClaudeUnverified},
		{"alternate-method", `printf '{"authMethod":"api_key","configDirectory":"%s"}' "$CLAUDE_CONFIG_DIR"`, ClaudeUnverified},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := authFixture(t, tc.script)
			startTestWorker(t, e, workerServerRuntime{authProbe: probeClaudeAuth})
			c := newTestWorkerClient(e, &fakeWorkerAccounts{})
			got := c.checkClaudeAuth(context.Background(), e.identity)
			if got.State != tc.want {
				t.Fatalf("state=%q want %q", got.State, tc.want)
			}
			// Inspect the actual serialized worker response, not just the client view.
			conn, err := net.Dial("unix", e.socket)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			conn.SetDeadline(time.Now().Add(3 * time.Second))
			if err := WriteFrame(conn, rpc.Request{ID: "check", Method: "worker.auth_status", Params: json.RawMessage(`{"user_id":"usr_b"}`)}); err != nil {
				t.Fatal(err)
			}
			var raw json.RawMessage
			if err := ReadFrame(conn, &raw); err != nil {
				t.Fatal(err)
			}
			want := `{"kind":"response","response":{"id":"check","result":{"state":"` + string(tc.want) + `"}}}`
			if !bytes.Equal(raw, []byte(want)) {
				t.Fatal("worker response was not the minimal status envelope")
			}
		})
	}
}

func TestNativeAuthTimeoutAndUID(t *testing.T) {
	e := authFixture(t, `exec /bin/sleep 30`)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	before := time.Now()
	if probeClaudeAuth(ctx, e.identity, e.claudeBin) != ClaudeUnverified || ctx.Err() != context.DeadlineExceeded || time.Since(before) > 2*time.Second {
		t.Fatal("timeout did not fail closed promptly")
	}
	e = authFixture(t, loggedInFixture)
	other := e.identity
	other.UID++
	if probeClaudeAuth(context.Background(), other, e.claudeBin) != ClaudeUnverified {
		t.Fatal("accepted wrong uid")
	}
	config := filepath.Join(e.home, ".claude")
	if err := os.Rename(config, config+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(config+".old", config); err != nil {
		t.Fatal(err)
	}
	if probeClaudeAuth(context.Background(), e.identity, e.claudeBin) != ClaudeUnverified {
		t.Fatal("accepted symlinked config")
	}
}

func TestNativeAuthDeniedBeforeProbe(t *testing.T) {
	for _, mode := range []string{"unbound", "wrong-user", "wrong-peer", "wrong-worker", "disabled", "unexpected-field", "duplicate"} {
		t.Run(mode, func(t *testing.T) {
			e := newTestWorkerEnv(t)
			var calls atomic.Int32
			rt := workerServerRuntime{authProbe: func(context.Context, WorkerIdentity, string) ClaudeAuthState { calls.Add(1); return ClaudeLoggedIn }}
			if mode == "disabled" {
				rt.authProbe = nil
			}
			if mode == "wrong-peer" {
				rt.peerIdentity = func(*net.UnixConn) (Peer, error) { return Peer{UID: 999}, nil }
			}
			startTestWorker(t, e, rt)
			c := newTestWorkerClient(e, &fakeWorkerAccounts{})
			member := e.identity
			switch mode {
			case "unbound":
				member.UserID = ""
			case "wrong-user":
				member.UserID = "usr_other"
			case "wrong-worker":
				member.UID++
			case "unexpected-field", "duplicate":
				raw := `{"user_id":"usr_b","path":"alternate"}`
				if mode == "duplicate" {
					raw = `{"user_id":"usr_other","user_id":"usr_b"}`
				}
				conn, err := net.Dial("unix", e.socket)
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(time.Second))
				if err = WriteFrame(conn, rpc.Request{ID: "check", Method: "worker.auth_status", Params: json.RawMessage(raw)}); err != nil {
					t.Fatal(err)
				}
				var frame rpc.Frame
				if ReadFrame(conn, &frame) != nil || frame.Response == nil || frame.Response.Error == nil || calls.Load() != 0 {
					t.Fatal("unsafe params reached probe")
				}
				return
			}
			if c.checkClaudeAuth(context.Background(), member).State != ClaudeUnverified || calls.Load() != 0 {
				t.Fatal("unexpected probe")
			}
		})
	}
	if runtime.GOOS != "darwin" && nativeProbe() != nil {
		t.Fatal("non-Mac native probe enabled")
	}
}

func TestNativeAuthOutputBoundary(t *testing.T) {
	const cfg = "/synthetic/.claude"
	const valid = `{"authMethod":"claude.ai","configDirectory":"/synthetic/.claude"}`
	if parseNativeStatus(strings.NewReader(valid), cfg) != ClaudeLoggedIn {
		t.Fatal("documented fields rejected")
	}
	for _, s := range []string{
		valid + "{}", valid + " garbage", valid + strings.Repeat(" ", 16384),
		`{"authMethod":"claude.ai","authMethod":"none","configDirectory":"/synthetic/.claude"}`,
		`{"authMethod":"oauth_token","configDirectory":"/synthetic/.claude"}`,
		`{"authMethod":"claude.ai","loggedIn":false,"configDirectory":"/synthetic/.claude"}`,
		`{"authMethod":"claude.ai","loggedIn":null,"configDirectory":"/synthetic/.claude"}`,
		`{"authMethod":"claude.ai"}`, `[]`, `null`,
	} {
		if parseNativeStatus(strings.NewReader(s), cfg) != ClaudeUnverified {
			t.Fatal("invalid output accepted")
		}
	}
	if authStatus("private-fixture").State != ClaudeUnverified {
		t.Fatal("unknown state escaped")
	}
}

func TestNativeAuthRequiresStartupBinding(t *testing.T) {
	for _, tc := range []struct {
		name, startup  string
		learn, allowed bool
	}{
		{"fresh", "", false, false},
		{"learned-by-status", "", true, false},
		{"trusted-match", "usr_b", false, true},
		{"trusted-mismatch", "usr_other", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newTestWorkerEnv(t)
			member := e.identity
			e.identity.UserID = tc.startup
			var calls atomic.Int32
			startTestWorker(t, e, workerServerRuntime{authProbe: func(context.Context, WorkerIdentity, string) ClaudeAuthState {
				calls.Add(1)
				return ClaudeLoggedIn
			}})
			c := newTestWorkerClient(e, &fakeWorkerAccounts{})
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if tc.learn {
				status, err := c.Status(ctx, member)
				if err != nil || status.UserID != member.UserID {
					t.Fatal("ordinary status did not establish legacy binding", err)
				}
			}
			got := c.checkClaudeAuth(ctx, member)
			if tc.allowed {
				if got.State != ClaudeLoggedIn || calls.Load() != 1 {
					t.Fatal("trusted binding rejected")
				}
			} else if got.State != ClaudeUnverified || calls.Load() != 0 {
				t.Fatal("untrusted binding reached CLI")
			}
		})
	}
}

// Both shells reap their own children on TERM. This avoids relying on the
// container's PID 1 to reap orphaned grandchildren. The leaf inherits stdout.
const authTreeFixture = `set +e
trap 'wait; exit 0' TERM
/bin/sh -c '
 trap "wait; exit 0" TERM
 /bin/sleep 20 &
 echo "$$ $!" > "$HOME/descendants"
 wait
' &
echo "$$" > "$HOME/leader"
wait`

func waitAuthTree(t *testing.T, home string) []int {
	t.Helper()
	until := time.Now().Add(2 * time.Second)
	for time.Now().Before(until) {
		leader, _ := os.ReadFile(filepath.Join(home, "leader"))
		children, _ := os.ReadFile(filepath.Join(home, "descendants"))
		var a, b, c int
		if _, err := fmt.Sscan(string(leader)+" "+string(children), &a, &b, &c); err == nil && a > 1 && b > 1 && c > 1 {
			for _, pid := range []int{a, b, c} {
				pgid, err := syscall.Getpgid(pid)
				if err != nil || pgid != a {
					t.Fatal("synthetic process not in isolated probe group", err)
				}
			}
			return []int{a, b, c}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("synthetic tree failed to start")
	return nil
}

func TestNativeAuthProcessTree(t *testing.T) {
	for _, mode := range []string{"timeout", "disconnect"} {
		t.Run(mode, func(t *testing.T) {
			e := authFixture(t, authTreeFixture)
			finished := make(chan ClaudeAuthState, 1)
			server := startTestWorker(t, e, workerServerRuntime{authProbe: func(ctx context.Context, member WorkerIdentity, bin string) ClaudeAuthState {
				if mode == "timeout" {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, 750*time.Millisecond)
					defer cancel()
				}
				state := probeClaudeAuth(ctx, member, bin)
				finished <- state
				return state
			}})
			conn, err := net.Dial("unix", e.socket)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			send := func(id, method string) {
				t.Helper()
				if err := WriteFrame(conn, rpc.Request{ID: id, Method: method, Params: json.RawMessage(`{"user_id":"usr_b"}`)}); err != nil {
					t.Fatal(err)
				}
			}
			read := func(id string) json.RawMessage {
				t.Helper()
				var frame rpc.Frame
				if err := ReadFrame(conn, &frame); err != nil {
					t.Fatal(err)
				}
				if frame.Kind != rpc.FrameResponse || frame.Response == nil || frame.Response.ID != id || frame.Response.Error != nil {
					t.Fatal("framing or response ID mismatch")
				}
				return frame.Response.Result
			}
			conn.SetDeadline(time.Now().Add(3 * time.Second))
			send("auth", "worker.auth_status")
			pids := waitAuthTree(t, e.home)
			// A pipelined frame must still reach the original connection reader.
			send("status", "worker.status")
			read("status")
			start := time.Now()
			if mode == "disconnect" {
				if err := conn.Close(); err != nil {
					t.Fatal(err)
				}
			} else if string(read("auth")) != `{"state":"unverified"}` {
				t.Fatal("timeout did not fail closed")
			}
			select {
			case state := <-finished:
				if state != ClaudeUnverified {
					t.Fatal("interrupted probe returned an authenticated state")
				}
			case <-time.After(2 * time.Second):
				t.Fatal("probe outlived requester")
			}
			if time.Since(start) > 2*time.Second {
				t.Fatal("probe teardown too slow")
			}
			for _, pid := range pids {
				if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
					t.Fatalf("synthetic process %d remains: %v", pid, err)
				}
			}
			if !waitProcessGroupGone(pids[0], time.Now()) {
				t.Fatal("process group still present")
			}
			conn.Close()
			server.cancel()
			if err := server.wait(t, time.Second); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestNativeAuthKillEscalation(t *testing.T) {
	e := authFixture(t, `trap "" TERM
echo "$$" > "$HOME/leader"
exec /bin/sleep 20`)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	if probeClaudeAuth(ctx, e.identity, e.claudeBin) != ClaudeUnverified || time.Since(start) > 2*time.Second {
		t.Fatal("failed to stop TERM-resistant probe")
	}
	raw, err := os.ReadFile(filepath.Join(e.home, "leader"))
	var pid int
	if err != nil {
		t.Fatal(err)
	}
	if _, err = fmt.Sscan(string(raw), &pid); err != nil || pid <= 1 || !waitProcessGroupGone(pid, time.Now()) {
		t.Fatal("TERM-resistant group remains")
	}
}
