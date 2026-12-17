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
	if err := s.bindUser(p.UserID); err != nil {
		_ = wc.writeError(req.ID, err)
		return
	}
	if s.self.UID == s.serviceUID {
		_ = wc.writeResponse(req.ID, authStatus(ClaudeUnverified))
		return
	}
	ctx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
	defer cancel()
	state := s.rt.authProbe(ctx, s.self, s.claudeBin)
	_ = wc.writeResponse(req.ID, authStatus(state))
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
	cmd := exec.CommandContext(ctx, bin, "auth", "status")
	cmd.Env = buildClaudeEnv(self, nil)
	cmd.Dir = self.Home
	cmd.WaitDelay = 250 * time.Millisecond
	// No PTY or stdin. Stderr goes to the null device. Parse the bounded stream
	// inside the worker without retaining command output or forwarding errors.
	input, output := io.Pipe()
	cmd.Stdout = output
	result := make(chan ClaudeAuthState, 1)
	go func() {
		defer input.Close()
		result <- parseNativeStatus(input, config)
	}()
	err := cmd.Run()
	output.Close()
	state := <-result
	if ctx.Err() != nil {
		return ClaudeUnverified
	}
	if err == nil && state == ClaudeLoggedIn {
		return state
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 && state == ClaudeLoggedOut {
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
