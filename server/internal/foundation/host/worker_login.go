package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol/rpc"
)

const (
	loginScanLimit  = 64 * 1024
	loginSessionTTL = 10 * time.Minute
)

type loginSpec struct {
	Path string
	Args []string
	Env  []string
	Dir  string
}

type loginProcess interface {
	Output() <-chan []byte
	Write([]byte) error
	Wait() (int, error)
	Stop() error
}

type loginRunner interface {
	Start(context.Context, loginSpec) (loginProcess, error)
}

type osLoginRunner struct{}

func (osLoginRunner) Start(ctx context.Context, spec loginSpec) (loginProcess, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if spec.Path == "" {
		return nil, errors.New("host: 缺少登入執行檔")
	}

	cmd := exec.Command(spec.Path, spec.Args...)
	env := make([]string, len(spec.Env))
	copy(env, spec.Env)
	cmd.Env = env
	cmd.Dir = spec.Dir

	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 40, Cols: 120})
	if err != nil {
		return nil, fmt.Errorf("host: 啟動登入 PTY: %w", err)
	}
	cmd.Env = nil

	p := &osLoginProcess{
		cmd:        cmd,
		ptmx:       ptmx,
		pgid:       cmd.Process.Pid,
		out:        make(chan []byte, 64),
		readerDone: make(chan struct{}),
		reaped:     make(chan struct{}),
		cancelCh:   make(chan struct{}),
	}
	go p.readLoop()
	go p.reap()
	return p, nil
}

type osLoginProcess struct {
	cmd        *exec.Cmd
	ptmx       *os.File
	pgid       int
	out        chan []byte
	readerDone chan struct{}
	reaped     chan struct{}
	cancelCh   chan struct{}
	cancelOnce sync.Once
	stopMu     sync.Mutex
	writeMu    sync.Mutex
	exitCode   int
	waitErr    error
}

func (p *osLoginProcess) Output() <-chan []byte { return p.out }

func (p *osLoginProcess) readLoop() {
	defer close(p.readerDone)
	defer close(p.out)
	defer p.ptmx.Close()
	buf := make([]byte, 4096)
	for {
		n, err := p.ptmx.Read(buf)
		if n > 0 {
			chunk := append([]byte(nil), buf[:n]...)
			select {
			case p.out <- chunk:
			case <-p.cancelCh:
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func (p *osLoginProcess) reap() {
	p.waitErr = p.cmd.Wait()
	p.exitCode = exitCodeFromState(p.cmd.ProcessState)
	close(p.reaped)
}

func (p *osLoginProcess) Write(data []byte) error {
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	select {
	case <-p.reaped:
		return io.ErrClosedPipe
	default:
	}
	_, err := p.ptmx.Write(data)
	return err
}

func (p *osLoginProcess) Wait() (int, error) {
	<-p.reaped
	select {
	case <-p.readerDone:
	case <-time.After(workerKillGrace):
		_ = p.ptmx.Close()
		<-p.readerDone
	}
	return p.exitCode, p.waitErr
}

func (p *osLoginProcess) Stop() error {
	p.stopMu.Lock()
	defer p.stopMu.Unlock()
	p.cancelOnce.Do(func() { close(p.cancelCh) })

	_ = syscall.Kill(-p.pgid, syscall.SIGTERM)
	termDeadline := time.Now().Add(workerTermGrace)
	if waitClosed(p.reaped, termDeadline) && waitProcessGroupGone(p.pgid, termDeadline) {
		return nil
	}

	_ = syscall.Kill(-p.pgid, syscall.SIGKILL)
	killDeadline := time.Now().Add(workerKillGrace)
	if waitClosed(p.reaped, killDeadline) && waitProcessGroupGone(p.pgid, killDeadline) {
		return nil
	}
	return errWorkerStopUnconfirmed
}

type workerLogin struct {
	server        *workerServer
	id            string
	engine        string
	owner         *workerConn
	subscribers   map[*workerConn]string
	state         string
	url           string
	token         []byte
	proc          loginProcess
	expiresAt     time.Time
	expiryTimer   workerTimer
	ready         chan struct{}
	readyOnce     sync.Once
	done          chan struct{}
	doneOnce      sync.Once
	procReady     chan struct{}
	procReadyOnce sync.Once
	codeCh        chan string
	codeOnce      sync.Once
	stopOnce      sync.Once
	stopErr       error
}

func terminalLoginState(state string) bool {
	return state == "completed" || state == "failed"
}

func (s *workerServer) handleLoginRequest(wc *workerConn, req rpc.Request) {
	var params workerLoginParams
	if len(req.Params) == 0 || json.Unmarshal(req.Params, &params) != nil {
		_ = wc.writeError(req.ID, invalidRequest("errors.invalid_request"))
		return
	}
	engine, ok := supportedLoginEngine(params.Engine)
	if !ok {
		_ = wc.writeError(req.ID, notAvailable("errors.login_not_available"))
		return
	}
	if !safePathComponent(params.LoginID) {
		_ = wc.writeError(req.ID, invalidRequest("errors.invalid_request"))
		return
	}

	s.mu.Lock()
	if s.shuttingDown {
		s.mu.Unlock()
		_ = wc.writeError(req.ID, workerUnavailable("errors.worker_unavailable"))
		return
	}
	if entry := s.logins[params.LoginID]; entry != nil {
		if entry.engine != engine {
			s.mu.Unlock()
			_ = wc.writeError(req.ID, conflictError("errors.login_conflict"))
			return
		}
		entry.subscribers[wc] = req.ID
		s.wg.Add(1)
		s.mu.Unlock()
		wc.setLogin(entry)
		go func() {
			defer s.wg.Done()
			s.serveLoginRequest(wc, req.ID, entry)
		}()
		return
	}

	entry := &workerLogin{
		server:      s,
		id:          params.LoginID,
		engine:      engine,
		owner:       wc,
		subscribers: map[*workerConn]string{wc: req.ID},
		state:       "starting",
		expiresAt:   s.rt.clock.Now().Add(loginSessionTTL),
		ready:       make(chan struct{}),
		done:        make(chan struct{}),
		procReady:   make(chan struct{}),
		codeCh:      make(chan string, 1),
	}
	entry.expiryTimer = s.rt.clock.AfterFunc(loginSessionTTL, func() { s.expireLogin(entry) })
	s.logins[params.LoginID] = entry
	s.wg.Add(2)
	s.mu.Unlock()
	wc.setLogin(entry)

	go func() {
		defer s.wg.Done()
		s.runLogin(entry)
	}()
	go func() {
		defer s.wg.Done()
		s.serveLoginRequest(wc, req.ID, entry)
	}()
}

func (s *workerServer) serveLoginRequest(wc *workerConn, reqID string, entry *workerLogin) {
	<-entry.ready
	s.mu.Lock()
	state := entry.state
	url := entry.url
	s.mu.Unlock()

	if state == "pending" && url != "" {
		login := &protocol.LoginSession{
			ID:        entry.id,
			UserID:    s.self.UserID,
			URL:       url,
			State:     "pending",
			ExpiresAt: entry.expiresAt,
		}
		if err := wc.writeFrame(rpc.Frame{Kind: rpc.FrameLogin, Login: login}); err != nil {
			return
		}
	}

	<-entry.done
	s.mu.Lock()
	finalState := entry.state
	token := append([]byte(nil), entry.token...)
	s.mu.Unlock()
	defer zeroBytes(token)

	if finalState == "completed" && len(token) > 0 {
		_ = wc.writeResponse(reqID, workerLoginResult{State: "completed", Token: token})
		return
	}
	_ = wc.writeError(reqID, invalidRequest("errors.login_failed"))
}

func (s *workerServer) runLogin(entry *workerLogin) {
	spec := loginSpec{
		Path: s.claudeBin,
		Args: []string{"setup-token"},
		Env: []string{
			"PATH=" + defaultWorkerPath,
			"HOME=" + s.self.Home,
			"CLAUDE_CONFIG_DIR=" + filepath.Join(s.self.Home, ".claude"),
		},
		Dir: s.self.Home,
	}
	proc, err := s.rt.loginRunner.Start(s.ctx, spec)
	if err != nil {
		s.finishLogin(entry, "failed", nil)
		return
	}

	s.mu.Lock()
	entry.proc = proc
	entry.procReadyOnce.Do(func() { close(entry.procReady) })
	s.mu.Unlock()

	var buffer strings.Builder
	var token []byte
	var codeSent bool

	for {
		select {
		case chunk, ok := <-proc.Output():
			if !ok {
				goto exited
			}
			s.touch()
			if buffer.Len() < loginScanLimit {
				remaining := loginScanLimit - buffer.Len()
				if len(chunk) > remaining {
					chunk = chunk[:remaining]
				}
				buffer.Write(chunk)
			}
			clean := stripANSI(buffer.String())
			s.mu.Lock()
			if entry.url == "" {
				if found := findLoginURL(clean); found != "" {
					entry.url = found
					entry.state = "pending"
					entry.readyOnce.Do(func() { close(entry.ready) })
				}
			}
			s.mu.Unlock()
			if token == nil {
				token = findLoginToken(clean)
			}
			if token != nil {
				_ = s.stopLoginProcess(entry)
				goto exited
			}
		case code := <-entry.codeCh:
			if codeSent {
				continue
			}
			codeSent = true
			s.touch()
			_ = proc.Write([]byte(code + "\r"))
		case <-s.ctx.Done():
			_ = s.stopLoginProcess(entry)
			goto exited
		}
	}

exited:
	_, _ = proc.Wait()
	if token == nil {
		token = findLoginToken(stripANSI(buffer.String()))
	}
	if token != nil {
		s.finishLogin(entry, "completed", token)
		return
	}
	s.finishLogin(entry, "failed", nil)
}

func (s *workerServer) finishLogin(entry *workerLogin, state string, token []byte) {
	s.mu.Lock()
	if terminalLoginState(entry.state) {
		s.mu.Unlock()
		zeroBytes(token)
		return
	}
	entry.state = state
	if state == "completed" {
		entry.token = append([]byte(nil), token...)
	}
	entry.proc = nil
	if entry.expiryTimer != nil {
		entry.expiryTimer.Stop()
		entry.expiryTimer = nil
	}
	entry.readyOnce.Do(func() { close(entry.ready) })
	entry.procReadyOnce.Do(func() { close(entry.procReady) })
	s.mu.Unlock()
	zeroBytes(token)
	s.touch()
	entry.doneOnce.Do(func() { close(entry.done) })
}

func (s *workerServer) expireLogin(entry *workerLogin) {
	s.mu.Lock()
	terminal := terminalLoginState(entry.state)
	s.mu.Unlock()
	if terminal {
		return
	}
	s.stopLogin(entry)
}

func (s *workerServer) handleLoginCode(wc *workerConn, raw json.RawMessage) {
	var params workerLoginCodeParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return
	}
	entry := wc.getLogin()
	if entry == nil || entry.id != params.LoginID {
		return
	}
	code := strings.TrimSpace(params.Code)
	if code == "" || len(code) > 4096 {
		return
	}
	entry.codeOnce.Do(func() {
		select {
		case entry.codeCh <- code:
		default:
		}
	})
	s.touch()
}

func (s *workerServer) stopLogin(entry *workerLogin) {
	select {
	case <-entry.procReady:
	case <-entry.done:
		return
	}
	s.mu.Lock()
	terminal := terminalLoginState(entry.state)
	proc := entry.proc
	s.mu.Unlock()
	if terminal || proc == nil {
		return
	}
	if err := s.stopLoginProcessWith(entry, proc); err != nil {
		return
	}
	<-entry.done
}

func (s *workerServer) stopLoginProcess(entry *workerLogin) error {
	s.mu.Lock()
	proc := entry.proc
	s.mu.Unlock()
	return s.stopLoginProcessWith(entry, proc)
}

func (s *workerServer) stopLoginProcessWith(entry *workerLogin, proc loginProcess) error {
	if proc == nil {
		return nil
	}
	entry.stopOnce.Do(func() {
		entry.stopErr = proc.Stop()
	})
	return entry.stopErr
}

var (
	ansiEscapeRE = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b[()][A-Za-z0-9]|\x1b[@-_]`)
	loginURLRE   = regexp.MustCompile(`https?://[A-Za-z0-9._~:/?#@!$&'()*+,;=%-]+`)
	tokenREs     = []*regexp.Regexp{
		regexp.MustCompile(`sk-ant-[A-Za-z0-9_\-]+`),
		regexp.MustCompile(`sk-[A-Za-z0-9_\-]{16,}`),
	}
	redactREs = []*regexp.Regexp{
		regexp.MustCompile(`sk-ant-[A-Za-z0-9_\-]+`),
		regexp.MustCompile(`sk-[A-Za-z0-9_\-]{16,}`),
		regexp.MustCompile(`(?i)Bearer\s+[A-Za-z0-9._~+/\-]+=*`),
		regexp.MustCompile(`eyJ[A-Za-z0-9_\-]+\.[A-Za-z0-9_\-]+\.[A-Za-z0-9_\-]+`),
	}
)

func stripANSI(text string) string {
	text = ansiEscapeRE.ReplaceAllString(text, "")
	return strings.ReplaceAll(text, "\r", "")
}

func findLoginURL(text string) string {
	matches := loginURLRE.FindAllString(text, -1)
	var fallback string
	for _, match := range matches {
		match = strings.TrimRight(match, ".,;:)]}>\"'")
		if match == "" {
			continue
		}
		lower := strings.ToLower(match)
		if strings.Contains(lower, "oauth") || strings.Contains(lower, "authorize") ||
			strings.Contains(lower, "claude.ai") || strings.Contains(lower, "anthropic.com") {
			return match
		}
		if fallback == "" {
			fallback = match
		}
	}
	return fallback
}

func findLoginToken(text string) []byte {
	for _, re := range tokenREs {
		if match := re.FindString(text); match != "" {
			return []byte(match)
		}
	}
	return nil
}

func redactSecrets(text string, secrets ...string) string {
	for _, secret := range secrets {
		if len(secret) < 8 {
			continue
		}
		text = strings.ReplaceAll(text, secret, "<redacted>")
	}
	for _, re := range redactREs {
		text = re.ReplaceAllString(text, "<redacted>")
	}
	return text
}
