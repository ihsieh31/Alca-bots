package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol/rpc"
)

const (
	workerRequestTimeout = 10 * time.Second
	workerStopTimeout    = 15 * time.Second
)

var memberNameRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,23}$`)

func invalidRequest(messageKey string) *protocol.Error {
	return &protocol.Error{Code: "invalid_request", MessageKey: messageKey}
}

func workerUnavailable(messageKey string) *protocol.Error {
	return &protocol.Error{Code: "worker_unavailable", MessageKey: messageKey}
}

func conflictError(messageKey string) *protocol.Error {
	return &protocol.Error{Code: "conflict", MessageKey: messageKey}
}

func notAvailable(messageKey string) *protocol.Error {
	return &protocol.Error{Code: "not_available", MessageKey: messageKey}
}

func notFound(messageKey string) *protocol.Error {
	return &protocol.Error{Code: "not_found", MessageKey: messageKey}
}

func asProtocolError(err error, code, messageKey string) *protocol.Error {
	var pe *protocol.Error
	if errors.As(err, &pe) && pe != nil {
		return pe
	}
	return &protocol.Error{Code: code, MessageKey: messageKey}
}

func shortMemberName(name string) (string, error) {
	short := strings.TrimPrefix(name, "alca-")
	if !memberNameRE.MatchString(short) {
		return "", invalidRequest("errors.invalid_member_name")
	}
	return short, nil
}

func safePathComponent(value string) bool {
	if value == "" || len(value) > 128 || value == "." || value == ".." {
		return false
	}
	for i, r := range value {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= 'A' && r <= 'Z':
		case r >= '0' && r <= '9':
		case r == '_' || r == '-' || r == '.':
		default:
			return false
		}
		if i == 0 && !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')) {
			return false
		}
	}
	return true
}

func safeRelativePath(p string) bool {
	if p == "" || len(p) > 512 || strings.ContainsRune(p, 0) || strings.ContainsRune(p, '\\') || filepath.IsAbs(p) {
		return false
	}
	if path.Clean(p) != p || p == "." || p == ".." || strings.HasPrefix(p, "../") {
		return false
	}
	return true
}

func safeOptionValue(value string) bool {
	if value == "" || len(value) > 128 || value[0] == '-' {
		return false
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f || unicode.IsSpace(r) {
			return false
		}
	}
	return true
}

func workerSocketPath(identity WorkerIdentity) (string, error) {
	if identity.Home == "" {
		return "", invalidRequest("errors.invalid_worker_identity")
	}
	short, err := shortMemberName(identity.Name)
	if err != nil {
		return "", err
	}
	home := filepath.Clean(identity.Home)
	dataRoot := filepath.Dir(filepath.Dir(home))
	if dataRoot == "." || dataRoot == string(filepath.Separator) {
		return "", invalidRequest("errors.invalid_worker_identity")
	}
	return filepath.Join(dataRoot, "run", "workers", short, "worker.sock"), nil
}

func supportedLoginEngine(engine string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(engine)) {
	case "claude", "claude_code", "claude-code", "claude_sub":
		return "claude", true
	default:
		return "", false
	}
}

type workerStartParams struct {
	RunID            string          `json:"run_id"`
	AttemptID        string          `json:"attempt_id"`
	InputSnapshotID  string          `json:"input_snapshot_id"`
	WorkspaceVersion string          `json:"workspace_version"`
	Bundle           protocol.Bundle `json:"bundle"`
	ResumeRef        string          `json:"resume_ref,omitempty"`
	Model            string          `json:"model"`
	Token            []byte          `json:"token,omitempty"`
}

func (p workerStartParams) fingerprint() (string, error) {
	encoded, err := json.Marshal(p)
	if err != nil {
		return "", fmt.Errorf("host: 序列化 attempt 指紋: %w", err)
	}
	defer zeroBytes(encoded)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), nil
}

func validateWorkerStartParams(p workerStartParams) error {
	if !safePathComponent(p.RunID) || !safePathComponent(p.AttemptID) || !safePathComponent(p.InputSnapshotID) {
		return invalidRequest("errors.invalid_attempt_reference")
	}
	if !safePathComponent(p.WorkspaceVersion) {
		return invalidRequest("errors.invalid_workspace_version")
	}
	if !safeOptionValue(p.Model) {
		return invalidRequest("errors.invalid_model")
	}
	if p.ResumeRef != "" && !safeOptionValue(p.ResumeRef) {
		return invalidRequest("errors.invalid_resume_ref")
	}
	for name := range p.Bundle.InstructionFiles {
		if !safeRelativePath(name) {
			return invalidRequest("errors.invalid_instruction_file")
		}
	}
	for _, dir := range p.Bundle.SkillDirs {
		if !safeRelativePath(dir) {
			return invalidRequest("errors.invalid_skill_dir")
		}
	}
	return nil
}

type workerStartResult struct {
	State     string `json:"state"`
	RunID     string `json:"run_id,omitempty"`
	AttemptID string `json:"attempt_id,omitempty"`
	ExitCode  int    `json:"exit_code,omitempty"`
}

func (r workerStartResult) terminal() bool {
	switch r.State {
	case "completed", "failed", "cancelled":
		return true
	default:
		return false
	}
}

type workerCancelParams struct {
	RunID     string `json:"run_id"`
	AttemptID string `json:"attempt_id"`
}

type workerCancelResult struct {
	State string `json:"state"`
}

type workerLoginParams struct {
	Engine  string `json:"engine"`
	LoginID string `json:"login_id"`
}

type workerLoginCodeParams struct {
	LoginID string `json:"login_id"`
	Code    string `json:"code"`
}

type workerLoginResult struct {
	State string `json:"state"`
	Token []byte `json:"token,omitempty"`
}

type workerClientRuntime struct {
	peerIdentity  func(*net.UnixConn) (Peer, error)
	dial          func(string) (*net.UnixConn, error)
	dialTimeout   time.Duration
	retryInterval time.Duration
	newID         func(prefix string) (string, error)
}

func defaultWorkerClientRuntime() workerClientRuntime {
	return workerClientRuntime{
		peerIdentity:  PeerIdentity,
		dial:          dialWorkerSocket,
		dialTimeout:   5 * time.Second,
		retryInterval: 50 * time.Millisecond,
		newID:         protocol.NewID,
	}
}

func dialWorkerSocket(socket string) (*net.UnixConn, error) {
	return net.DialUnix("unix", nil, &net.UnixAddr{Name: socket, Net: "unix"})
}

type workerClient struct {
	accounts   Accounts
	serviceUID uint32
	version    string
	rt         workerClientRuntime
}

var (
	_ Workers = (*workerClient)(nil)
	_ Logins  = (*workerClient)(nil)
)

// NewWorkers 回傳以 helper 按需啟動成員 worker、再經 unix socket 派工的實作。
func NewWorkers(a Accounts, serviceUID uint32, version string) (Workers, Logins) {
	client := newWorkerClient(a, serviceUID, version, defaultWorkerClientRuntime())
	return client, client
}

func newWorkerClient(a Accounts, serviceUID uint32, version string, rt workerClientRuntime) *workerClient {
	if rt.peerIdentity == nil {
		rt.peerIdentity = PeerIdentity
	}
	if rt.dial == nil {
		rt.dial = dialWorkerSocket
	}
	if rt.dialTimeout <= 0 {
		rt.dialTimeout = 5 * time.Second
	}
	if rt.retryInterval <= 0 {
		rt.retryInterval = 50 * time.Millisecond
	}
	if rt.newID == nil {
		rt.newID = protocol.NewID
	}
	return &workerClient{accounts: a, serviceUID: serviceUID, version: version, rt: rt}
}

func (c *workerClient) ensureAndDial(ctx context.Context, identity WorkerIdentity) (*net.UnixConn, error) {
	if c.accounts == nil {
		return nil, workerUnavailable("errors.worker_unavailable")
	}
	if identity.UID == 0 {
		return nil, invalidRequest("errors.invalid_worker_identity")
	}
	short, err := shortMemberName(identity.Name)
	if err != nil {
		return nil, err
	}
	socket, err := workerSocketPath(identity)
	if err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := c.accounts.EnsureWorker(ctx, short); err != nil {
		return nil, asProtocolError(err, "worker_unavailable", "errors.worker_unavailable")
	}

	deadline := time.Now().Add(c.rt.dialTimeout)
	var conn *net.UnixConn
	for {
		conn, err = c.rt.dial(socket)
		if err == nil {
			break
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if time.Now().After(deadline) {
			return nil, workerUnavailable("errors.worker_unavailable")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(c.rt.retryInterval):
		}
	}
	peer, err := c.rt.peerIdentity(conn)
	if err != nil || peer.UID != identity.UID {
		_ = conn.Close()
		return nil, workerUnavailable("errors.worker_unavailable")
	}
	return conn, nil
}

func (c *workerClient) request(ctx context.Context, conn *net.UnixConn, reqID, method string, params any) (rpc.Frame, error) {
	var raw json.RawMessage
	if params != nil {
		encoded, err := json.Marshal(params)
		if err != nil {
			return rpc.Frame{}, invalidRequest("errors.invalid_request")
		}
		raw = encoded
	}
	req := rpc.Request{ID: reqID, Method: method, Params: raw}
	_ = conn.SetWriteDeadline(time.Now().Add(workerRequestTimeout))
	err := WriteFrame(conn, req)
	if params != nil {
		zeroBytes(raw)
	}
	if err != nil {
		_ = conn.SetWriteDeadline(time.Time{})
		return rpc.Frame{}, workerUnavailable("errors.worker_unavailable")
	}
	_ = conn.SetWriteDeadline(time.Time{})
	return readWorkerFrame(ctx, conn)
}

func readWorkerFrame(ctx context.Context, conn net.Conn) (rpc.Frame, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	type result struct {
		frame rpc.Frame
		err   error
	}
	ch := make(chan result, 1)
	go func() {
		var raw json.RawMessage
		if err := ReadFrame(conn, &raw); err != nil {
			ch <- result{err: err}
			return
		}
		frame, err := decodeWorkerFrame(raw)
		ch <- result{frame: frame, err: err}
	}()
	select {
	case r := <-ch:
		return r.frame, r.err
	case <-ctx.Done():
		_ = conn.Close()
		return rpc.Frame{}, ctx.Err()
	}
}

func decodeWorkerFrame(raw json.RawMessage) (rpc.Frame, error) {
	var probe struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return rpc.Frame{}, err
	}
	if probe.Kind != "" {
		var frame rpc.Frame
		if err := json.Unmarshal(raw, &frame); err != nil {
			return rpc.Frame{}, err
		}
		return frame, nil
	}
	if probe.ID != "" {
		var resp rpc.Response
		if err := json.Unmarshal(raw, &resp); err != nil {
			return rpc.Frame{}, err
		}
		return rpc.Frame{Kind: rpc.FrameResponse, Response: &resp}, nil
	}
	return rpc.Frame{}, errors.New("host: 無法辨識的 worker frame")
}

func (c *workerClient) Spawn(ctx context.Context, spec SpawnSpec) (Process, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	params := workerStartParams{
		RunID:            spec.RunID,
		AttemptID:        spec.AttemptID,
		InputSnapshotID:  spec.InputSnapshotID,
		WorkspaceVersion: spec.WorkspaceVersion,
		Bundle:           spec.Bundle,
		ResumeRef:        spec.ResumeRef,
		Model:            spec.Model,
		Token:            append([]byte(nil), spec.Token...),
	}
	if err := validateWorkerStartParams(params); err != nil {
		zeroBytes(params.Token)
		return nil, err
	}
	conn, err := c.ensureAndDial(ctx, spec.Member)
	if err != nil {
		zeroBytes(params.Token)
		return nil, err
	}
	reqID, err := c.rt.newID("req")
	if err != nil {
		zeroBytes(params.Token)
		_ = conn.Close()
		return nil, workerUnavailable("errors.worker_unavailable")
	}
	frame, err := c.request(ctx, conn, reqID, string(rpc.MethodWorkerStart), params)
	zeroBytes(params.Token)
	if err != nil {
		_ = conn.Close()
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		return nil, asProtocolError(err, "worker_unavailable", "errors.worker_unavailable")
	}
	p := newWorkerProcessClient(c, conn, spec.Member, spec.RunID, spec.AttemptID)
	if frame.Kind == rpc.FrameResponse && frame.Response != nil {
		if frame.Response.ID != reqID {
			_ = conn.Close()
			return nil, workerUnavailable("errors.worker_unavailable")
		}
		if frame.Response.Error != nil {
			_ = conn.Close()
			return nil, frame.Response.Error
		}
		var result workerStartResult
		if err := json.Unmarshal(frame.Response.Result, &result); err != nil {
			_ = conn.Close()
			return nil, workerUnavailable("errors.worker_unavailable")
		}
		if result.terminal() {
			_ = conn.Close()
			p.finishWithResult(result)
			return p, nil
		}
		go p.readLoop(conn, reqID, nil)
		return p, nil
	}
	if frame.Kind == rpc.FrameRaw {
		go p.readLoop(conn, reqID, []json.RawMessage{append(json.RawMessage(nil), frame.Raw...)})
		return p, nil
	}
	_ = conn.Close()
	return nil, workerUnavailable("errors.worker_unavailable")
}

func (c *workerClient) Status(ctx context.Context, identity WorkerIdentity) (WorkerStatus, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	conn, err := c.ensureAndDial(ctx, identity)
	if err != nil {
		return WorkerStatus{}, err
	}
	defer conn.Close()
	reqID, err := c.rt.newID("req")
	if err != nil {
		return WorkerStatus{}, workerUnavailable("errors.worker_unavailable")
	}
	deadline := time.Now().Add(workerRequestTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = conn.SetDeadline(deadline)
	frame, err := c.request(ctx, conn, reqID, string(rpc.MethodWorkerStatus), nil)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return WorkerStatus{}, err
		}
		return WorkerStatus{}, asProtocolError(err, "worker_unavailable", "errors.worker_unavailable")
	}
	if frame.Response == nil || frame.Response.ID != reqID {
		return WorkerStatus{}, workerUnavailable("errors.worker_unavailable")
	}
	if frame.Response.Error != nil {
		return WorkerStatus{}, frame.Response.Error
	}
	var status WorkerStatus
	if err := json.Unmarshal(frame.Response.Result, &status); err != nil {
		return WorkerStatus{}, workerUnavailable("errors.worker_unavailable")
	}
	if status.UserID != "" && identity.UserID != "" && status.UserID != identity.UserID {
		return WorkerStatus{}, workerUnavailable("errors.worker_unavailable")
	}
	if status.Version == "" {
		status.Version = c.version
	}
	if status.ActiveAttemptIDs == nil {
		status.ActiveAttemptIDs = []string{}
	}
	sort.Strings(status.ActiveAttemptIDs)
	return status, nil
}

func (c *workerClient) StopAttempt(ctx context.Context, identity WorkerIdentity, runID, attemptID string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if !safePathComponent(runID) || !safePathComponent(attemptID) {
		return invalidRequest("errors.invalid_attempt_reference")
	}
	conn, err := c.ensureAndDial(ctx, identity)
	if err != nil {
		return err
	}
	defer conn.Close()
	reqID, err := c.rt.newID("req")
	if err != nil {
		return workerUnavailable("errors.worker_unavailable")
	}
	deadline := time.Now().Add(workerStopTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = conn.SetDeadline(deadline)
	frame, err := c.request(ctx, conn, reqID, string(rpc.MethodWorkerCancel), workerCancelParams{RunID: runID, AttemptID: attemptID})
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		return asProtocolError(err, "worker_unavailable", "errors.worker_unavailable")
	}
	if frame.Response == nil || frame.Response.ID != reqID {
		return workerUnavailable("errors.worker_unavailable")
	}
	if frame.Response.Error != nil {
		return frame.Response.Error
	}
	var result workerCancelResult
	if err := json.Unmarshal(frame.Response.Result, &result); err != nil {
		return workerUnavailable("errors.worker_unavailable")
	}
	if result.State != "stopped" {
		return workerUnavailable("errors.worker_stop_unconfirmed")
	}
	return nil
}

func (c *workerClient) StartLogin(ctx context.Context, identity WorkerIdentity, engine string) (LoginFlow, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	normalized, ok := supportedLoginEngine(engine)
	if !ok {
		return nil, notAvailable("errors.login_not_available")
	}
	conn, err := c.ensureAndDial(ctx, identity)
	if err != nil {
		return nil, err
	}
	reqID, err := c.rt.newID("req")
	if err != nil {
		_ = conn.Close()
		return nil, workerUnavailable("errors.worker_unavailable")
	}
	loginID, err := c.rt.newID("login")
	if err != nil {
		_ = conn.Close()
		return nil, workerUnavailable("errors.worker_unavailable")
	}
	encoded, err := json.Marshal(workerLoginParams{Engine: normalized, LoginID: loginID})
	if err != nil {
		_ = conn.Close()
		return nil, invalidRequest("errors.invalid_request")
	}
	_ = conn.SetWriteDeadline(time.Now().Add(workerRequestTimeout))
	if err := WriteFrame(conn, rpc.Request{ID: reqID, Method: string(rpc.MethodWorkerLogin), Params: encoded}); err != nil {
		_ = conn.Close()
		return nil, workerUnavailable("errors.worker_unavailable")
	}
	_ = conn.SetWriteDeadline(time.Time{})
	for {
		frame, err := readWorkerFrame(ctx, conn)
		if err != nil {
			_ = conn.Close()
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return nil, err
			}
			return nil, asProtocolError(err, "worker_unavailable", "errors.worker_unavailable")
		}
		if frame.Kind == rpc.FrameLogin && frame.Login != nil {
			if frame.Login.ID != "" && frame.Login.ID != loginID {
				continue
			}
			if frame.Login.UserID != "" && identity.UserID != "" && frame.Login.UserID != identity.UserID {
				_ = conn.Close()
				return nil, workerUnavailable("errors.worker_unavailable")
			}
			if frame.Login.URL == "" {
				continue
			}
			return &workerLoginFlow{conn: conn, reqID: reqID, loginID: loginID, url: frame.Login.URL}, nil
		}
		if frame.Kind == rpc.FrameResponse && frame.Response != nil {
			_ = conn.Close()
			if frame.Response.Error != nil {
				return nil, frame.Response.Error
			}
			return nil, workerUnavailable("errors.login_unavailable")
		}
	}
}

type workerLoginFlow struct {
	mu      sync.Mutex
	conn    *net.UnixConn
	reqID   string
	loginID string
	url     string
	closed  bool
}

func (f *workerLoginFlow) URL(ctx context.Context) (string, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return "", err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return "", workerUnavailable("errors.login_closed")
	}
	return f.url, nil
}

func (f *workerLoginFlow) Complete(ctx context.Context, code string) ([]byte, error) {
	code = strings.TrimSpace(code)
	if code == "" {
		return nil, invalidRequest("errors.invalid_login_code")
	}
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return nil, workerUnavailable("errors.login_closed")
	}
	conn := f.conn
	reqID := f.reqID
	loginID := f.loginID
	f.mu.Unlock()

	raw, err := json.Marshal(workerLoginCodeParams{LoginID: loginID, Code: code})
	if err != nil {
		return nil, invalidRequest("errors.invalid_login_code")
	}
	_ = conn.SetWriteDeadline(time.Now().Add(workerRequestTimeout))
	if err := WriteFrame(conn, rpc.Frame{Kind: rpc.FrameLoginCode, Raw: raw}); err != nil {
		zeroBytes(raw)
		_ = conn.Close()
		return nil, workerUnavailable("errors.worker_unavailable")
	}
	zeroBytes(raw)
	_ = conn.SetWriteDeadline(time.Time{})
	for {
		frame, err := readWorkerFrame(ctx, conn)
		if err != nil {
			_ = conn.Close()
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return nil, err
			}
			return nil, asProtocolError(err, "worker_unavailable", "errors.worker_unavailable")
		}
		if frame.Kind == rpc.FrameLogin && frame.Login != nil {
			if frame.Login.ID != "" && frame.Login.ID != loginID {
				continue
			}
			continue
		}
		if frame.Kind != rpc.FrameResponse || frame.Response == nil || frame.Response.ID != reqID {
			continue
		}
		if frame.Response.Error != nil {
			return nil, frame.Response.Error
		}
		var result workerLoginResult
		if err := json.Unmarshal(frame.Response.Result, &result); err != nil {
			return nil, workerUnavailable("errors.worker_unavailable")
		}
		if result.State != "completed" || len(result.Token) == 0 {
			zeroBytes(result.Token)
			return nil, invalidRequest("errors.login_failed")
		}
		token := append([]byte(nil), result.Token...)
		zeroBytes(result.Token)
		return token, nil
	}
}

func (f *workerLoginFlow) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return nil
	}
	f.closed = true
	return f.conn.Close()
}

type workerProcessClient struct {
	client     *workerClient
	conn       *net.UnixConn
	member     WorkerIdentity
	runID      string
	attempt    string
	out        chan json.RawMessage
	done       chan struct{}
	cancelCh   chan struct{}
	cancelOnce sync.Once
	finishOnce sync.Once
	mu         sync.Mutex
	err        error
}

func newWorkerProcessClient(client *workerClient, conn *net.UnixConn, member WorkerIdentity, runID, attemptID string) *workerProcessClient {
	return &workerProcessClient{
		client:   client,
		conn:     conn,
		member:   member,
		runID:    runID,
		attempt:  attemptID,
		out:      make(chan json.RawMessage, 128),
		done:     make(chan struct{}),
		cancelCh: make(chan struct{}),
	}
}

func (p *workerProcessClient) Output() <-chan json.RawMessage { return p.out }

func (p *workerProcessClient) finish(err error) {
	p.finishOnce.Do(func() {
		p.mu.Lock()
		p.err = err
		p.mu.Unlock()
		close(p.out)
		close(p.done)
	})
}

func (p *workerProcessClient) finishWithResult(result workerStartResult) {
	if !result.terminal() {
		return
	}
	var err error
	if result.State == "failed" {
		err = workerUnavailable("errors.engine_failed")
	}
	p.finish(err)
}

func (p *workerProcessClient) Wait(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-p.done:
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *workerProcessClient) Cancel(ctx context.Context) error {
	p.cancelOnce.Do(func() { close(p.cancelCh) })
	if err := p.client.StopAttempt(ctx, p.member, p.runID, p.attempt); err != nil {
		if p.conn != nil {
			_ = p.conn.Close()
		}
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-p.done:
		return nil
	case <-ctx.Done():
		if p.conn != nil {
			_ = p.conn.Close()
		}
		return ctx.Err()
	}
}

func (p *workerProcessClient) emit(line json.RawMessage) bool {
	copyLine := append(json.RawMessage(nil), line...)
	select {
	case p.out <- copyLine:
		return true
	case <-p.cancelCh:
		return false
	}
}

func (p *workerProcessClient) readLoop(conn *net.UnixConn, reqID string, initial []json.RawMessage) {
	defer conn.Close()
	for _, line := range initial {
		if !p.emit(line) {
			p.finish(nil)
			return
		}
	}
	for {
		var raw json.RawMessage
		if err := ReadFrame(conn, &raw); err != nil {
			p.finish(workerUnavailable("errors.worker_unavailable"))
			return
		}
		frame, err := decodeWorkerFrame(raw)
		if err != nil {
			p.finish(workerUnavailable("errors.worker_unavailable"))
			return
		}
		switch frame.Kind {
		case rpc.FrameRaw:
			if len(frame.Raw) == 0 || !json.Valid(frame.Raw) {
				continue
			}
			if !p.emit(frame.Raw) {
				p.finish(nil)
				return
			}
		case rpc.FrameResponse:
			if frame.Response == nil || frame.Response.ID != reqID {
				continue
			}
			if frame.Response.Error != nil {
				p.finish(frame.Response.Error)
				return
			}
			var result workerStartResult
			if err := json.Unmarshal(frame.Response.Result, &result); err != nil {
				p.finish(workerUnavailable("errors.worker_unavailable"))
				return
			}
			if !result.terminal() {
				continue
			}
			p.finishWithResult(result)
			return
		}
	}
}

func zeroBytes(b []byte) {
	for i := range b {
		b[i] = 0
	}
}
