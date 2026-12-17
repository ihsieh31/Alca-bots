package host

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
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
