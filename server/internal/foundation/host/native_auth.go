package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol/rpc"
)

type ClaudeAuthState string

const (
	ClaudeLoggedIn   ClaudeAuthState = "logged_in"
	ClaudeLoggedOut  ClaudeAuthState = "logged_out"
	ClaudeUnverified ClaudeAuthState = "unverified"
)

type ClaudeAuthStatus struct {
	State ClaudeAuthState `json:"state"`
}
type authProbe func(context.Context, WorkerIdentity, string) ClaudeAuthState
type authBinding struct {
	UserID string `json:"user_id"`
}

func authStatus(state ClaudeAuthState) ClaudeAuthStatus {
	switch state {
	case ClaudeLoggedIn, ClaudeLoggedOut:
		return ClaudeAuthStatus{state}
	default:
		return ClaudeAuthStatus{ClaudeUnverified}
	}
}

// CheckClaudeAuth accepts only an owner-authorized identity resolved by the
// coordinator. It never returns worker errors, CLI metadata or account details.
func CheckClaudeAuth(ctx context.Context, accounts Accounts, serviceUID uint32, member WorkerIdentity) ClaudeAuthStatus {
	if nativeProbe() == nil || serviceUID == 0 || uint32(os.Geteuid()) != serviceUID || os.Getuid() != os.Geteuid() {
		return authStatus(ClaudeUnverified)
	}
	c := newWorkerClient(accounts, serviceUID, "", defaultWorkerClientRuntime())
	return c.checkClaudeAuth(ctx, member)
}

func (c *workerClient) checkClaudeAuth(ctx context.Context, member WorkerIdentity) ClaudeAuthStatus {
	unknown := authStatus(ClaudeUnverified)
	if member.UID == 0 || member.UID == c.serviceUID || !strings.HasPrefix(member.UserID, "usr_") || !safePathComponent(member.UserID) {
		return unknown
	}
	ctx, cancel := context.WithTimeout(ctx, workerRequestTimeout)
	defer cancel()
	if ctx.Err() != nil {
		return unknown
	}
	conn, err := c.ensureAndDial(ctx, member)
	if err != nil {
		return unknown
	}
	defer conn.Close()
	id, err := c.rt.newID("req")
	if err != nil {
		return unknown
	}
	frame, err := c.request(ctx, conn, id, string(rpc.MethodWorkerAuthStatus), authBinding{member.UserID})
	if err != nil || frame.Kind != rpc.FrameResponse || frame.Response == nil || frame.Response.ID != id || frame.Response.Error != nil {
		return unknown
	}
	// Accept the exact minimal encoding emitted by writeResponse.
	switch string(frame.Response.Result) {
	case `{"state":"logged_in"}`:
		return authStatus(ClaudeLoggedIn)
	case `{"state":"logged_out"}`:
		return authStatus(ClaudeLoggedOut)
	default:
		return unknown
	}
}

func (s *workerServer) handleAuthStatus(wc *workerConn, req rpc.Request) {
	if s.rt.authProbe == nil {
		_ = wc.writeError(req.ID, notAvailableError())
		return
	}
	var p authBinding
	if json.Unmarshal(req.Params, &p) != nil || p.UserID == "" {
		_ = wc.writeError(req.ID, invalidRequest("errors.invalid_request"))
		return
	}
	// Do not let additional fields or duplicate IDs bind a new worker.
	canonical, _ := json.Marshal(p)
	var compact bytes.Buffer
	if json.Compact(&compact, req.Params) != nil || !bytes.Equal(compact.Bytes(), canonical) {
		_ = wc.writeError(req.ID, invalidRequest("errors.invalid_request"))
		return
	}
	// A request cannot establish its own authority. appUserID may have been
	// learned from a prior RPC; only the immutable startup identity is trusted.
	if s.self.UserID == "" || s.self.UserID != p.UserID || s.userID() != p.UserID ||
		!strings.HasPrefix(p.UserID, "usr_") || !safePathComponent(p.UserID) || s.self.UID == s.serviceUID {
		_ = wc.writeError(req.ID, workerUnavailable("errors.invalid_worker_identity"))
		return
	}
	if !wc.authBusy.TryLock() {
		_ = wc.writeResponse(req.ID, authStatus(ClaudeUnverified))
		return
	}
	// Leave handleConn as the sole reader. EOF cancels this connection only.
	s.wg.Add(1)
	go func(id string) {
		defer s.wg.Done()
		ctx, cancel := context.WithTimeout(wc.ctx, 5*time.Second)
		defer cancel()
		state := s.rt.authProbe(ctx, s.self, s.claudeBin)
		if ctx.Err() != nil {
			state = ClaudeUnverified
		}
		wc.authBusy.Unlock()
		if wc.ctx.Err() == nil {
			_ = wc.writeResponse(id, authStatus(state))
		}
	}(req.ID)
}

func probeClaudeAuth(ctx context.Context, self WorkerIdentity, bin string) ClaudeAuthState {
	if self.UID == 0 || os.Getuid() != os.Geteuid() || uint32(os.Geteuid()) != self.UID || !filepath.IsAbs(bin) || !filepath.IsAbs(self.Home) || ctx.Err() != nil {
		return ClaudeUnverified
	}
	config := filepath.Join(self.Home, ".claude")
	for _, path := range []string{self.Home, config} {
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() || info.Sys().(*syscall.Stat_t).Uid != self.UID {
			return ClaudeUnverified
		}
	}
	cmd := exec.Command(bin, "auth", "status")
	cmd.Env = buildClaudeEnv(self, nil)
	cmd.Dir = self.Home
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// An explicit pipe lets Wait reap the leader independently of descendants
	// that inherit stdout. Keep the engine event reader out of this path.
	input, output, err := os.Pipe()
	if err != nil {
		return ClaudeUnverified
	}
	defer input.Close()
	cmd.Stdout = output
	err = cmd.Start()
	output.Close()
	if err != nil {
		return ClaudeUnverified
	}
	proc := &osProcess{cmd: cmd, pgid: cmd.Process.Pid, reaped: make(chan struct{}), cancelCh: make(chan struct{})}
	proc.started, _ = processStartIdentity(proc.pgid)
	go proc.reap()
	result := make(chan ClaudeAuthState, 1)
	go func() { result <- parseNativeStatus(input, config) }()
	select {
	case <-ctx.Done():
		if err := proc.stopWithGrace(250*time.Millisecond, time.Second); err != nil {
			// Process start metadata can be unavailable. Never bypass the group
			// identity check; the direct child handle is still owned by us.
			_ = cmd.Process.Kill()
		}
		return ClaudeUnverified
	case <-proc.reaped:
	}
	// A successful status invocation must not leave a process group behind.
	if !waitProcessGroupGone(proc.pgid, time.Now()) {
		_ = proc.stopWithGrace(250*time.Millisecond, time.Second)
		return ClaudeUnverified
	}
	var state ClaudeAuthState
	select {
	case <-ctx.Done():
		return ClaudeUnverified
	case state = <-result:
	}
	if ctx.Err() != nil {
		return ClaudeUnverified
	}
	if proc.waitErr == nil && state == ClaudeLoggedIn {
		return state
	}
	var exit *exec.ExitError
	if errors.As(proc.waitErr, &exit) && exit.ExitCode() == 1 && state == ClaudeLoggedOut {
		return state
	}
	return ClaudeUnverified
}

// Ignore all unneeded fields without decoding them into account objects.
type omittedAuthValue struct{}

func (*omittedAuthValue) UnmarshalJSON([]byte) error { return nil }

func parseNativeStatus(input io.Reader, config string) ClaudeAuthState {
	limited := &io.LimitedReader{R: input, N: 16385}
	dec := json.NewDecoder(limited)
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return ClaudeUnverified
	}
	var method, dir string
	var logged *bool
	seen := map[string]bool{}
	for dec.More() {
		key, err := dec.Token()
		name, ok := key.(string)
		if err != nil || !ok || seen[name] {
			return ClaudeUnverified
		}
		seen[name] = true
		var dst any = &omittedAuthValue{}
		switch name {
		case "authMethod":
			dst = &method
		case "configDirectory":
			dst = &dir
		case "loggedIn":
			dst = &logged
		}
		if dec.Decode(dst) != nil {
			return ClaudeUnverified
		}
	}
	if t, err := dec.Token(); err != nil || t != json.Delim('}') {
		return ClaudeUnverified
	}
	if _, err := dec.Token(); err != io.EOF || limited.N == 0 || dir != config || (seen["loggedIn"] && logged == nil) {
		return ClaudeUnverified
	}
	if method == "claude.ai" && (logged == nil || *logged) {
		return ClaudeLoggedIn
	}
	if method == "none" && (logged == nil || !*logged) {
		return ClaudeLoggedOut
	}
	return ClaudeUnverified
}
