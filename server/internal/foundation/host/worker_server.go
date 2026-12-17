package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol/rpc"
)

const (
	workerIdleTimeout   = 120 * time.Second
	workerServerVersion = protocol.MinClientVersion
	workerWriteTimeout  = 10 * time.Second
)

type workerServerRuntime struct {
	authProbe    authProbe
	peerIdentity func(*net.UnixConn) (Peer, error)
	runner       processRunner
	loginRunner  loginRunner
	clock        workerClock
	idleTimeout  time.Duration
}

func defaultWorkerServerRuntime() workerServerRuntime {
	return workerServerRuntime{
		peerIdentity: PeerIdentity,
		authProbe:    nativeProbe(),
		runner:       osProcessRunner{},
		loginRunner:  osLoginRunner{},
		clock:        realWorkerClock{},
		idleTimeout:  workerIdleTimeout,
	}
}

// ServeWorker 以成員身分在 listener 上服務 coordinator 的 worker RPC。
// 只接受 _alca（serviceUID）的連線，只啟用固定的 claudeBin 與工作區根目錄；
// 沒有活動 120 秒後自行關閉 listener 並返回 nil。
func ServeWorker(ctx context.Context, listener *net.UnixListener, self WorkerIdentity, serviceUID uint32, claudeBin string, workspaceRoot string) error {
	return serveWorkerWithRuntime(ctx, listener, self, serviceUID, claudeBin, workspaceRoot, defaultWorkerServerRuntime())
}

type workerListener interface {
	AcceptUnix() (*net.UnixConn, error)
	Close() error
}

func serveWorkerWithRuntime(ctx context.Context, listener workerListener, self WorkerIdentity, serviceUID uint32, claudeBin, workspaceRoot string, rt workerServerRuntime) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validateWorkerServerArgs(listener, self, serviceUID, claudeBin, workspaceRoot); err != nil {
		return err
	}
	if rt.peerIdentity == nil {
		rt.peerIdentity = PeerIdentity
	}
	if rt.runner == nil {
		rt.runner = osProcessRunner{}
	}
	if rt.loginRunner == nil {
		rt.loginRunner = osLoginRunner{}
	}
	if rt.clock == nil {
		rt.clock = realWorkerClock{}
	}
	if rt.idleTimeout <= 0 {
		rt.idleTimeout = workerIdleTimeout
	}

	s := &workerServer{
		self:          self,
		serviceUID:    serviceUID,
		claudeBin:     claudeBin,
		workspaceRoot: workspaceRoot,
		rt:            rt,
		listener:      listener,
		attempts:      make(map[attemptKey]*workerAttempt),
		logins:        make(map[string]*workerLogin),
		conns:         make(map[*workerConn]struct{}),
		shutdownDone:  make(chan struct{}),
	}
	s.appUserID = self.UserID
	journal, err := openAttemptJournal(self.Home)
	s.journal = journal
	if err != nil {
		return fmt.Errorf("host: 開啟 worker 狀態: %w", err)
	}
	defer s.journal.root.Close()
	s.recovered, s.recoveryErr = s.journal.recover()
	s.ctx, s.cancel = context.WithCancel(ctx)
	defer s.cancel()

	s.mu.Lock()
	s.lastActivity = s.rt.clock.Now()
	s.scheduleIdleLocked(s.rt.idleTimeout)
	s.mu.Unlock()

	serveDone := make(chan struct{})
	defer close(serveDone)
	go func() {
		select {
		case <-ctx.Done():
			s.shutdown()
		case <-serveDone:
		}
	}()

	var acceptErr error
	for {
		conn, err := listener.AcceptUnix()
		if err != nil {
			s.mu.Lock()
			stopping := s.shuttingDown
			s.mu.Unlock()
			if stopping || ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				acceptErr = nil
			} else {
				acceptErr = err
			}
			break
		}
		s.mu.Lock()
		if s.shuttingDown {
			s.mu.Unlock()
			_ = conn.Close()
			continue
		}
		wc := newWorkerConn(s, conn)
		s.conns[wc] = struct{}{}
		s.touchLocked()
		s.wg.Add(1)
		s.mu.Unlock()
		go func() {
			defer s.wg.Done()
			s.handleConn(wc)
		}()
	}

	s.shutdown()
	s.wg.Wait()
	if acceptErr != nil {
		return fmt.Errorf("host: 接受 worker 連線: %w", acceptErr)
	}
	return nil
}

func validateWorkerServerArgs(listener workerListener, self WorkerIdentity, serviceUID uint32, claudeBin, workspaceRoot string) error {
	if listener == nil {
		return errors.New("host: ServeWorker 需要非空的 listener")
	}
	if _, err := shortMemberName(self.Name); err != nil {
		return invalidRequest("errors.invalid_worker_identity")
	}
	if self.Home == "" || !filepath.IsAbs(self.Home) || self.UID == 0 {
		return invalidRequest("errors.invalid_worker_identity")
	}
	if serviceUID == 0 {
		return invalidRequest("errors.invalid_worker_identity")
	}
	if strings.TrimSpace(claudeBin) == "" || strings.ContainsRune(claudeBin, 0) || !filepath.IsAbs(claudeBin) {
		return invalidRequest("errors.invalid_request")
	}
	if strings.TrimSpace(workspaceRoot) == "" || strings.ContainsRune(workspaceRoot, 0) {
		return invalidRequest("errors.invalid_request")
	}
	return nil
}

type workerServer struct {
	self          WorkerIdentity
	serviceUID    uint32
	claudeBin     string
	workspaceRoot string
	rt            workerServerRuntime
	listener      workerListener

	ctx    context.Context
	cancel context.CancelFunc

	journal      *attemptJournal
	recovered    map[attemptKey]attemptRecord
	recoveryErr  error
	appUserID    string
	mu           sync.Mutex
	attempts     map[attemptKey]*workerAttempt
	logins       map[string]*workerLogin
	conns        map[*workerConn]struct{}
	lastActivity time.Time
	idleTimer    workerTimer
	shuttingDown bool

	wg           sync.WaitGroup
	shutdownOnce sync.Once
	shutdownDone chan struct{}
}

func (s *workerServer) touch() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.touchLocked()
}

func (s *workerServer) touchLocked() {
	if s.shuttingDown {
		return
	}
	s.lastActivity = s.rt.clock.Now()
	s.scheduleIdleLocked(s.rt.idleTimeout)
}

func (s *workerServer) scheduleIdleLocked(d time.Duration) {
	if s.shuttingDown {
		return
	}
	if s.idleTimer != nil {
		s.idleTimer.Stop()
	}
	s.idleTimer = s.rt.clock.AfterFunc(d, s.onIdleTimer)
}

func (s *workerServer) onIdleTimer() {
	s.mu.Lock()
	if s.shuttingDown {
		s.mu.Unlock()
		return
	}
	if s.hasActiveLocked() {
		s.scheduleIdleLocked(s.rt.idleTimeout)
		s.mu.Unlock()
		return
	}
	remaining := s.rt.idleTimeout - s.rt.clock.Now().Sub(s.lastActivity)
	if remaining > 0 {
		s.scheduleIdleLocked(remaining)
		s.mu.Unlock()
		return
	}
	s.shuttingDown = true
	s.mu.Unlock()
	go s.shutdown()
}

func (s *workerServer) hasActiveLocked() bool {
	for _, a := range s.attempts {
		if !terminalAttemptState(a.state) {
			return true
		}
	}
	for _, l := range s.logins {
		if !terminalLoginState(l.state) {
			return true
		}
	}
	return false
}

func (s *workerServer) shutdown() {
	s.shutdownOnce.Do(func() {
		defer close(s.shutdownDone)
		s.cancel()

		s.mu.Lock()
		s.shuttingDown = true
		if s.idleTimer != nil {
			s.idleTimer.Stop()
			s.idleTimer = nil
		}
		conns := make([]*workerConn, 0, len(s.conns))
		for wc := range s.conns {
			conns = append(conns, wc)
		}
		attempts := make([]*workerAttempt, 0)
		for _, a := range s.attempts {
			if !terminalAttemptState(a.state) {
				attempts = append(attempts, a)
			}
		}
		logins := make([]*workerLogin, 0)
		for _, l := range s.logins {
			if !terminalLoginState(l.state) {
				logins = append(logins, l)
			}
		}
		s.mu.Unlock()

		_ = s.listener.Close()
		for _, wc := range conns {
			wc.close()
		}

		var stops sync.WaitGroup
		for _, a := range attempts {
			stops.Add(1)
			go func(a *workerAttempt) {
				defer stops.Done()
				_ = s.cancelAttempt(a)
			}(a)
		}
		for _, l := range logins {
			stops.Add(1)
			go func(l *workerLogin) {
				defer stops.Done()
				s.stopLogin(l)
			}(l)
		}
		stops.Wait()

		s.mu.Lock()
		for _, l := range s.logins {
			zeroBytes(l.token)
			l.token = nil
		}
		s.mu.Unlock()
	})
	<-s.shutdownDone
}

type workerConn struct {
	ctx      context.Context
	cancel   context.CancelFunc
	authBusy sync.Mutex
	server   *workerServer
	conn     *net.UnixConn
	writeMu  sync.Mutex
	mu       sync.Mutex
	closed   bool
	login    *workerLogin
}

func newWorkerConn(server *workerServer, conn *net.UnixConn) *workerConn {
	ctx, cancel := context.WithCancel(server.ctx)
	return &workerConn{server: server, conn: conn, ctx: ctx, cancel: cancel}
}

func (c *workerConn) close() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	c.mu.Unlock()
	c.cancel()
	_ = c.conn.Close()
}

func (c *workerConn) setLogin(entry *workerLogin) {
	c.mu.Lock()
	c.login = entry
	c.mu.Unlock()
}

func (c *workerConn) getLogin() *workerLogin {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.login
}

func (c *workerConn) writeFrame(frame any) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return net.ErrClosed
	}
	_ = c.conn.SetWriteDeadline(time.Now().Add(workerWriteTimeout))
	err := WriteFrame(c.conn, frame)
	_ = c.conn.SetWriteDeadline(time.Time{})
	return err
}

func (c *workerConn) writeResponse(reqID string, result any) error {
	var raw json.RawMessage
	if result != nil {
		encoded, err := json.Marshal(result)
		if err != nil {
			return err
		}
		raw = encoded
		defer zeroBytes(raw)
	}
	return c.writeFrame(rpc.Frame{Kind: rpc.FrameResponse, Response: &rpc.Response{ID: reqID, Result: raw}})
}

func (c *workerConn) writeError(reqID string, err error) error {
	pe := asProtocolError(err, "worker_unavailable", "errors.worker_unavailable")
	return c.writeFrame(rpc.Frame{Kind: rpc.FrameResponse, Response: &rpc.Response{ID: reqID, Error: pe}})
}

func (s *workerServer) handleConn(wc *workerConn) {
	defer func() {
		wc.close()
		s.cleanupConn(wc)
	}()

	peer, err := s.rt.peerIdentity(wc.conn)
	if err != nil || peer.UID != s.serviceUID {
		return
	}
	s.touch()

	for {
		var raw json.RawMessage
		if err := ReadFrame(wc.conn, &raw); err != nil {
			return
		}
		s.touch()
		frame, req, err := decodeWorkerInbound(raw)
		if err != nil {
			return
		}
		if frame.Kind != "" {
			if frame.Kind == rpc.FrameLoginCode {
				s.handleLoginCode(wc, frame.Raw)
			}
			continue
		}
		if req.ID == "" {
			_ = wc.writeError("", invalidRequest("errors.invalid_request"))
			continue
		}
		if req.Method == "" {
			_ = wc.writeError(req.ID, invalidRequest("errors.invalid_request"))
			continue
		}
		if !rpc.Method(req.Method).IsWorker() {
			_ = wc.writeError(req.ID, invalidRequest("errors.unknown_method"))
			continue
		}
		if rpc.Method(req.Method) == rpc.MethodWorkerAuthStatus {
			s.handleAuthStatus(wc, req)
			continue
		}
		var binding struct {
			UserID string `json:"user_id"`
		}
		if len(req.Params) > 0 {
			_ = json.Unmarshal(req.Params, &binding)
		}
		if err := s.bindUser(binding.UserID); err != nil {
			_ = wc.writeError(req.ID, err)
			continue
		}
		switch rpc.Method(req.Method) {
		case rpc.MethodWorkerStatus:
			s.handleStatus(wc, req)
		case rpc.MethodWorkerStart:
			s.handleStart(wc, req)
		case rpc.MethodWorkerCancel:
			s.handleCancel(wc, req)
		case rpc.MethodWorkerLogin:
			s.handleLoginRequest(wc, req)
		}
	}
}

func decodeWorkerInbound(raw json.RawMessage) (rpc.Frame, rpc.Request, error) {
	var probe struct {
		Kind   string `json:"kind"`
		Method string `json:"method"`
		ID     string `json:"id"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return rpc.Frame{}, rpc.Request{}, err
	}
	if probe.Kind != "" {
		var frame rpc.Frame
		if err := json.Unmarshal(raw, &frame); err != nil {
			return rpc.Frame{}, rpc.Request{}, err
		}
		return frame, rpc.Request{}, nil
	}
	var req rpc.Request
	if err := json.Unmarshal(raw, &req); err != nil {
		return rpc.Frame{}, rpc.Request{}, err
	}
	return rpc.Frame{}, req, nil
}

func (s *workerServer) handleStatus(wc *workerConn, req rpc.Request) {
	s.mu.Lock()
	if s.recoveryErr != nil {
		s.mu.Unlock()
		_ = wc.writeError(req.ID, workerUnavailable("errors.worker_stop_unconfirmed"))
		return
	}
	userID := s.appUserID
	active := make([]string, 0)
	for _, a := range s.attempts {
		if !terminalAttemptState(a.state) {
			active = append(active, a.key.attemptID)
		}
	}
	s.mu.Unlock()
	sort.Strings(active)

	_ = wc.writeResponse(req.ID, WorkerStatus{
		UserID:           userID,
		Version:          workerServerVersion,
		ActiveAttemptIDs: active,
	})
}

type attemptKey struct {
	runID     string
	attemptID string
}

type workerAttempt struct {
	server       *workerServer
	key          attemptKey
	fingerprint  string
	state        string
	exitCode     int
	startErr     error
	proc         processHandle
	owner        *workerConn
	subscribers  map[*workerConn]string
	ready        chan struct{}
	readyOnce    sync.Once
	done         chan struct{}
	doneOnce     sync.Once
	workspaceDir string
	manifest     workspaceManifest
	record       attemptRecord

	cancelRequested bool
	stopOnce        sync.Once
	stopErr         error
}

func terminalAttemptState(state string) bool {
	switch state {
	case "completed", "failed", "cancelled":
		return true
	default:
		return false
	}
}

func (s *workerServer) handleStart(wc *workerConn, req rpc.Request) {
	var params workerStartParams
	if len(req.Params) == 0 || json.Unmarshal(req.Params, &params) != nil {
		zeroBytes(params.Token)
		_ = wc.writeError(req.ID, invalidRequest("errors.invalid_request"))
		return
	}
	if err := validateWorkerStartParams(params); err != nil {
		zeroBytes(params.Token)
		_ = wc.writeError(req.ID, err)
		return
	}
	fp, err := params.fingerprint()
	if err != nil {
		zeroBytes(params.Token)
		_ = wc.writeError(req.ID, workerUnavailable("errors.worker_unavailable"))
		return
	}
	key := attemptKey{runID: params.RunID, attemptID: params.AttemptID}

	s.mu.Lock()
	if _, ok := s.recovered[key]; ok || s.recoveryErr != nil {
		s.mu.Unlock()
		zeroBytes(params.Token)
		_ = wc.writeError(req.ID, workerUnavailable("errors.worker_stop_unconfirmed"))
		return
	}
	if existing, ok := s.attempts[key]; ok {
		s.mu.Unlock()
		zeroBytes(params.Token)
		if existing.fingerprint != fp {
			_ = wc.writeError(req.ID, conflictError("errors.attempt_conflict"))
			return
		}
		s.serveAttemptReplay(wc, req.ID, existing)
		return
	}
	attempt := &workerAttempt{
		server:      s,
		key:         key,
		fingerprint: fp,
		state:       "starting",
		owner:       wc,
		subscribers: map[*workerConn]string{wc: req.ID},
		ready:       make(chan struct{}),
		done:        make(chan struct{}),
	}
	s.attempts[key] = attempt
	s.mu.Unlock()

	startErr := s.startAttempt(attempt, params)
	zeroBytes(params.Token)

	s.mu.Lock()
	if startErr != nil {
		attempt.startErr = startErr
		if attempt.record.Generation != "" && !attempt.record.Stopped {
			s.recoveryErr = startErr
		}
		attempt.state = "failed"
		s.mu.Unlock()
		s.touch()
		attempt.readyOnce.Do(func() { close(attempt.ready) })
		attempt.doneOnce.Do(func() { close(attempt.done) })
		_ = wc.writeError(req.ID, startErr)
		return
	}
	if s.shuttingDown {
		proc := attempt.proc
		attempt.cancelRequested = true
		attempt.state = "cancelled"
		attempt.proc = nil
		attempt.readyOnce.Do(func() { close(attempt.ready) })
		attempt.doneOnce.Do(func() { close(attempt.done) })
		s.mu.Unlock()
		if proc != nil {
			attempt.stopOnce.Do(func() { attempt.stopErr = proc.Stop() })
		}
		_ = wc.writeError(req.ID, workerUnavailable("errors.worker_unavailable"))
		return
	}
	attempt.state = "running"
	attempt.readyOnce.Do(func() { close(attempt.ready) })
	s.wg.Add(1)
	s.mu.Unlock()

	started := make(chan struct{})
	go func() {
		defer s.wg.Done()
		<-started
		s.pumpAttempt(attempt)
	}()

	err = wc.writeResponse(req.ID, workerStartResult{
		State:     "running",
		RunID:     params.RunID,
		AttemptID: params.AttemptID,
	})
	close(started)
	if err != nil {
		wc.close()
		go func() { _ = s.cancelAttempt(attempt) }()
		return
	}
}

func (s *workerServer) startAttempt(a *workerAttempt, p workerStartParams) error {
	workspaceDir, manifest, err := resolveFrozenWorkspace(s.workspaceRoot, s.self.Home, p.WorkspaceVersion)
	if err != nil {
		return asProtocolError(err, "worker_unavailable", "errors.worker_unavailable")
	}
	if manifest.version != p.WorkspaceVersion || manifest.sha256 != p.ManifestSHA256 {
		return workerUnavailable("errors.workspace_integrity")
	}
	if err := verifyWorkspaceManifest(workspaceDir, manifest); err != nil {
		return workerUnavailable("errors.workspace_integrity")
	}
	if _, err := writeBundle(s.self.Home, p.RunID, p.AttemptID, p.Bundle); err != nil {
		return asProtocolError(err, "worker_unavailable", "errors.worker_unavailable")
	}
	stdin, err := buildClaudeInput(p.Bundle)
	if err != nil {
		return workerUnavailable("errors.worker_unavailable")
	}
	env := buildClaudeEnv(s.self, p.Token)
	spec := processSpec{
		Path:  s.claudeBin,
		Args:  buildClaudeArgs(p),
		Env:   env,
		Dir:   workspaceDir,
		Stdin: stdin,
	}
	generation, err := protocol.NewID("gen")
	if err != nil {
		return err
	}
	a.record = attemptRecord{RunID: p.RunID, AttemptID: p.AttemptID, Generation: generation, Fingerprint: a.fingerprint}
	if err := s.journal.save(a.record); err != nil {
		return workerUnavailable("errors.worker_stop_unconfirmed")
	}
	proc, err := s.rt.runner.Start(s.ctx, spec)
	for i := range env {
		env[i] = ""
	}
	if err != nil {
		// Start 失敗時無法假設 fork 前就失敗；保留 pending 證據。
		return workerUnavailable("errors.worker_stop_unconfirmed")
	}
	if identified, ok := proc.(interface{ identity() (int, string, error) }); ok {
		pid, started, idErr := identified.identity()
		if idErr == nil {
			a.record.PID = pid
			a.record.Started = started
			idErr = s.journal.save(a.record)
		}
		if idErr != nil {
			_ = proc.Stop()
			return workerUnavailable("errors.worker_stop_unconfirmed")
		}
	}
	s.mu.Lock()
	a.workspaceDir = workspaceDir
	a.manifest = manifest
	a.proc = proc
	s.mu.Unlock()
	return nil
}

func (s *workerServer) serveAttemptReplay(wc *workerConn, reqID string, a *workerAttempt) {
	<-a.ready
	s.mu.Lock()
	if a.startErr != nil {
		err := a.startErr
		s.mu.Unlock()
		_ = wc.writeError(reqID, err)
		return
	}
	if terminalAttemptState(a.state) {
		result := workerStartResult{
			State:     a.state,
			RunID:     a.key.runID,
			AttemptID: a.key.attemptID,
			ExitCode:  a.exitCode,
		}
		s.mu.Unlock()
		_ = wc.writeResponse(reqID, result)
		return
	}
	a.subscribers[wc] = reqID
	s.mu.Unlock()
	_ = wc.writeResponse(reqID, workerStartResult{
		State:     "running",
		RunID:     a.key.runID,
		AttemptID: a.key.attemptID,
	})
}

func (s *workerServer) pumpAttempt(a *workerAttempt) {
	for line := range a.proc.Output() {
		if len(line) == 0 || !json.Valid(line) {
			continue
		}
		s.touch()
		s.broadcastRaw(a, line)
	}
	proc := a.proc
	code, waitErr := proc.Wait()
	// 即使主程序正常退出，也必須確認整個程序組已收回。
	stopErr := proc.Stop()
	verifyErr := verifyWorkspaceManifest(a.workspaceDir, a.manifest)

	if stopErr == nil {
		a.record.Stopped = true
		stopErr = s.journal.save(a.record)
	}
	s.mu.Lock()
	if stopErr != nil {
		s.recoveryErr = stopErr
	}
	if (verifyErr != nil || waitErr != nil || stopErr != nil) && !a.cancelRequested {
		a.state = "failed"
	} else if a.cancelRequested {
		a.state = "cancelled"
	} else if code == 0 {
		a.state = "completed"
	} else {
		a.state = "failed"
	}
	state := a.state
	a.exitCode = code
	a.proc = nil
	subs := make(map[*workerConn]string, len(a.subscribers))
	for wc, reqID := range a.subscribers {
		subs[wc] = reqID
	}
	a.subscribers = map[*workerConn]string{}
	s.mu.Unlock()

	result := workerStartResult{
		State:     state,
		RunID:     a.key.runID,
		AttemptID: a.key.attemptID,
		ExitCode:  code,
	}
	for wc, reqID := range subs {
		if err := wc.writeResponse(reqID, result); err != nil {
			wc.close()
		}
	}
	s.touch()
	a.doneOnce.Do(func() { close(a.done) })
}

func (s *workerServer) broadcastRaw(a *workerAttempt, line json.RawMessage) {
	type sub struct {
		wc    *workerConn
		reqID string
	}
	s.mu.Lock()
	subs := make([]sub, 0, len(a.subscribers))
	for wc, reqID := range a.subscribers {
		subs = append(subs, sub{wc: wc, reqID: reqID})
	}
	s.mu.Unlock()

	frame := rpc.Frame{Kind: rpc.FrameRaw, Raw: append(json.RawMessage(nil), line...)}
	for _, entry := range subs {
		if err := entry.wc.writeFrame(frame); err != nil {
			entry.wc.close()
		}
	}
}

func (s *workerServer) handleCancel(wc *workerConn, req rpc.Request) {
	var params workerCancelParams
	if len(req.Params) == 0 || json.Unmarshal(req.Params, &params) != nil {
		_ = wc.writeError(req.ID, invalidRequest("errors.invalid_request"))
		return
	}
	if !safePathComponent(params.RunID) || !safePathComponent(params.AttemptID) {
		_ = wc.writeError(req.ID, invalidRequest("errors.invalid_attempt_reference"))
		return
	}

	if err := s.stopKnownAttempt(attemptKey{params.RunID, params.AttemptID}); err != nil {
		_ = wc.writeError(req.ID, workerUnavailable("errors.worker_stop_unconfirmed"))
		return
	}
	_ = wc.writeResponse(req.ID, workerCancelResult{State: "stopped"})
}

func (s *workerServer) cancelAttempt(a *workerAttempt) error {
	s.mu.Lock()
	if terminalAttemptState(a.state) {
		s.mu.Unlock()
		return nil
	}
	a.cancelRequested = true
	state := a.state
	proc := a.proc
	s.mu.Unlock()

	if state == "starting" || proc == nil {
		<-a.ready
		s.mu.Lock()
		if terminalAttemptState(a.state) {
			s.mu.Unlock()
			return nil
		}
		a.cancelRequested = true
		proc = a.proc
		s.mu.Unlock()
		if proc == nil {
			return nil
		}
	}

	a.stopOnce.Do(func() {
		a.stopErr = proc.Stop()
	})
	if a.stopErr != nil {
		return a.stopErr
	}
	<-a.done
	return nil
}

func (s *workerServer) cleanupConn(wc *workerConn) {
	s.mu.Lock()
	delete(s.conns, wc)
	var attempts []*workerAttempt
	for _, a := range s.attempts {
		if _, ok := a.subscribers[wc]; ok {
			delete(a.subscribers, wc)
			if a.owner == wc && !terminalAttemptState(a.state) {
				attempts = append(attempts, a)
			}
		}
	}
	var logins []*workerLogin
	for _, l := range s.logins {
		if _, ok := l.subscribers[wc]; ok {
			delete(l.subscribers, wc)
			if l.owner == wc && !terminalLoginState(l.state) {
				logins = append(logins, l)
			}
		}
	}
	s.mu.Unlock()

	for _, a := range attempts {
		_ = s.cancelAttempt(a)
	}
	for _, l := range logins {
		s.stopLogin(l)
	}
}

func (s *workerServer) stopKnownAttempt(key attemptKey) error {
	s.mu.Lock()
	a := s.attempts[key]
	record, known := s.recovered[key]
	recoveryErr := s.recoveryErr
	s.mu.Unlock()
	if recoveryErr != nil {
		return recoveryErr
	}
	if a != nil {
		return s.cancelAttempt(a)
	}
	if known && record.Stopped {
		return nil
	}
	return errWorkerStopUnconfirmed
}

func (s *workerServer) bindUser(userID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if userID == "" {
		if s.appUserID != "" {
			return nil
		}
		return invalidRequest("errors.invalid_worker_identity")
	}
	if !strings.HasPrefix(userID, "usr_") || !safePathComponent(userID) {
		return invalidRequest("errors.invalid_worker_identity")
	}
	if s.appUserID != "" && s.appUserID != userID {
		return workerUnavailable("errors.invalid_worker_identity")
	}
	s.appUserID = userID
	return nil
}

func (s *workerServer) userID() string { s.mu.Lock(); defer s.mu.Unlock(); return s.appUserID }
