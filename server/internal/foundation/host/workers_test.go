package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol/rpc"
)

type fakeWorkerAccounts struct {
	mu      sync.Mutex
	ensured []string
}

func (f *fakeWorkerAccounts) CreateUser(context.Context, string) (UnixUser, error) {
	return UnixUser{}, nil
}
func (f *fakeWorkerAccounts) DisableUser(context.Context, string) error { return nil }
func (f *fakeWorkerAccounts) DeleteUser(context.Context, string) error  { return nil }
func (f *fakeWorkerAccounts) SetACL(context.Context, string, ACL) error { return nil }
func (f *fakeWorkerAccounts) StopWorker(context.Context, string) error  { return nil }
func (f *fakeWorkerAccounts) EnsureWorker(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ensured = append(f.ensured, name)
	return nil
}

type fakeProcess struct {
	out        chan json.RawMessage
	waitDone   chan struct{}
	stopCalled chan struct{}
	stopOnce   sync.Once
	finishOnce sync.Once
	stopErr    error
	exitCode   int
}

func newFakeProcess() *fakeProcess {
	return &fakeProcess{
		out:        make(chan json.RawMessage, 16),
		waitDone:   make(chan struct{}),
		stopCalled: make(chan struct{}),
	}
}

func (p *fakeProcess) Output() <-chan json.RawMessage { return p.out }

func (p *fakeProcess) Wait() (int, error) {
	<-p.waitDone
	return p.exitCode, nil
}

func (p *fakeProcess) finish() {
	p.finishOnce.Do(func() {
		close(p.out)
		close(p.waitDone)
	})
}

func (p *fakeProcess) Stop() error {
	p.stopOnce.Do(func() {
		close(p.stopCalled)
		if p.stopErr == nil {
			p.finish()
		}
	})
	return p.stopErr
}

type fakeProcessRunner struct {
	mu      sync.Mutex
	starts  []processSpec
	procs   []*fakeProcess
	stopErr error
}

func (r *fakeProcessRunner) Start(_ context.Context, spec processSpec) (processHandle, error) {
	copied := processSpec{
		Path:  spec.Path,
		Args:  append([]string(nil), spec.Args...),
		Env:   append([]string(nil), spec.Env...),
		Dir:   spec.Dir,
		Stdin: append([]byte(nil), spec.Stdin...),
	}
	p := newFakeProcess()
	p.stopErr = r.stopErr
	r.mu.Lock()
	r.starts = append(r.starts, copied)
	r.procs = append(r.procs, p)
	r.mu.Unlock()
	return p, nil
}

func (r *fakeProcessRunner) startCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.starts)
}

func (r *fakeProcessRunner) lastStart() processSpec {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.starts[len(r.starts)-1]
}

func (r *fakeProcessRunner) process(index int) *fakeProcess {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.procs[index]
}

type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*fakeTimer
}

type fakeTimer struct {
	clock    *fakeClock
	deadline time.Time
	fn       func()
	stopped  bool
	fired    bool
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Unix(1_700_000_000, 0).UTC()}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) AfterFunc(d time.Duration, fn func()) workerTimer {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &fakeTimer{clock: c, deadline: c.now.Add(d), fn: fn}
	c.timers = append(c.timers, t)
	return t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	now := c.now
	var due []func()
	for _, t := range c.timers {
		if !t.stopped && !t.fired && !t.deadline.After(now) {
			t.fired = true
			due = append(due, t.fn)
		}
	}
	c.mu.Unlock()
	for _, fn := range due {
		fn()
	}
}

func (t *fakeTimer) Stop() bool {
	t.clock.mu.Lock()
	defer t.clock.mu.Unlock()
	active := !t.stopped && !t.fired
	t.stopped = true
	return active
}

type fakeLoginProcess struct {
	out        chan []byte
	writes     chan string
	waitDone   chan struct{}
	stopCalled chan struct{}
	finishOnce sync.Once
	stopOnce   sync.Once
	stopErr    error
}

func newFakeLoginProcess() *fakeLoginProcess {
	return &fakeLoginProcess{
		out:        make(chan []byte, 16),
		writes:     make(chan string, 4),
		waitDone:   make(chan struct{}),
		stopCalled: make(chan struct{}),
	}
}

func (p *fakeLoginProcess) Output() <-chan []byte { return p.out }

func (p *fakeLoginProcess) Write(data []byte) error {
	select {
	case p.writes <- string(data):
		return nil
	default:
		return errors.New("writes buffer full")
	}
}

func (p *fakeLoginProcess) Wait() (int, error) {
	<-p.waitDone
	return 0, nil
}

func (p *fakeLoginProcess) finish() {
	p.finishOnce.Do(func() {
		close(p.out)
		close(p.waitDone)
	})
}

func (p *fakeLoginProcess) Stop() error {
	p.stopOnce.Do(func() {
		close(p.stopCalled)
		if p.stopErr == nil {
			p.finish()
		}
	})
	return p.stopErr
}

type fakeLoginRunner struct {
	mu      sync.Mutex
	specs   []loginSpec
	startFn func(loginSpec) (loginProcess, error)
}

func (r *fakeLoginRunner) Start(_ context.Context, spec loginSpec) (loginProcess, error) {
	copied := loginSpec{
		Path: spec.Path,
		Args: append([]string(nil), spec.Args...),
		Env:  append([]string(nil), spec.Env...),
		Dir:  spec.Dir,
	}
	r.mu.Lock()
	r.specs = append(r.specs, copied)
	fn := r.startFn
	r.mu.Unlock()
	if fn == nil {
		return nil, errors.New("fake login runner 未設定")
	}
	return fn(copied)
}

func (r *fakeLoginRunner) startCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.specs)
}

func (r *fakeLoginRunner) lastSpec() loginSpec {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.specs[len(r.specs)-1]
}

type testWorkerEnv struct {
	listener      *net.UnixListener
	home          string
	workspaceRoot string
	socket        string
	identity      WorkerIdentity
	serviceUID    uint32
	claudeBin     string
}

func newTestWorkerEnv(t *testing.T) *testWorkerEnv {
	t.Helper()
	// Keep the full pathname below macOS's 104-byte Unix socket buffer.
	// On macOS TMPDIR can be long, and /tmp resolves to /private/tmp.
	const socketSuffix = "data/run/workers/b/worker.sock"
	const prefix = "alca-t08-"
	dir := ""
	for _, root := range []string{os.TempDir(), "/tmp"} {
		root, err := filepath.EvalSymlinks(root)
		if err != nil {
			continue
		}
		candidate, err := os.MkdirTemp(root, prefix)
		if err != nil {
			continue
		}
		if len(filepath.Join(candidate, socketSuffix)) < 104 {
			dir = candidate
			break
		}
		_ = os.Remove(candidate)
	}
	if dir == "" {
		t.Fatal("找不到可使用的短 Unix socket 暫存路徑")
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	dataRoot := filepath.Join(dir, "data")
	home := filepath.Join(dataRoot, "homes", "b")
	workspaceRoot := filepath.Join(home, ".alca", "workspaces")
	socket := filepath.Join(dir, socketSuffix)
	for _, path := range []string{home, workspaceRoot, filepath.Dir(socket)} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatalf("建立目錄 %s: %v", path, err)
		}
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Skipf("需要可 bind unix socket 的主機環境；目前環境 %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })

	return &testWorkerEnv{
		listener:      listener,
		home:          home,
		workspaceRoot: workspaceRoot,
		socket:        socket,
		identity: WorkerIdentity{
			UserID: "usr_b",
			Name:   "alca-b",
			Home:   home,
			UID:    200,
		},
		serviceUID: 100,
		claudeBin:  "/usr/local/bin/claude",
	}
}

func (e *testWorkerEnv) makeWorkspace(t *testing.T, version string) string {
	t.Helper()
	dir := filepath.Join(e.workspaceRoot, version)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("建立 frozen workspace: %v", err)
	}
	writeTestManifest(t, dir, version, map[string]string{"task.txt": "ok"})
	return dir
}

func writeTestManifest(t *testing.T, dir, version string, files map[string]string) {
	t.Helper()
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	entries := make([]protocol.FileHash, 0, len(files))
	for _, name := range names {
		content := files[name]
		sum := sha256.Sum256([]byte(content))
		entries = append(entries, protocol.FileHash{
			Name:   name,
			SHA256: hex.EncodeToString(sum[:]),
			Size:   int64(len(content)),
		})
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatalf("建立 frozen 檔案目錄: %v", err)
		}
		if err := os.WriteFile(path, []byte(content), 0o400); err != nil {
			t.Fatalf("寫入 frozen 檔案: %v", err)
		}
	}
	manifest, err := json.Marshal(struct {
		Version string              `json:"version"`
		Files   []protocol.FileHash `json:"files"`
	}{Version: version, Files: entries})
	if err != nil {
		t.Fatalf("序列化 frozen manifest: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), manifest, 0o600); err != nil {
		t.Fatalf("寫入 frozen manifest: %v", err)
	}
}

func TestResolveFrozenWorkspaceVerifiesEveryFile(t *testing.T) {
	version := "ver_full"
	cases := []struct {
		name    string
		mutate  func(t *testing.T, dir string)
		wantErr string
	}{
		{name: "完整清單", mutate: func(*testing.T, string) {}},
		{name: "檔案 hash 不符", mutate: func(t *testing.T, dir string) {
			writeTestFileReplace(t, filepath.Join(dir, "a.txt"), "ALPHA")
		}, wantErr: "hash 不符"},
		{name: "檔案大小不符", mutate: func(t *testing.T, dir string) {
			writeTestFileReplace(t, filepath.Join(dir, "nested/b.md"), "beta!")
		}, wantErr: "大小不符"},
		{name: "缺少檔案", mutate: func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, "nested/b.md")); err != nil {
				t.Fatal(err)
			}
		}, wantErr: "缺少檔案"},
		{name: "多出檔案", mutate: func(t *testing.T, dir string) {
			writeTestFileReplace(t, filepath.Join(dir, "extra.txt"), "surprise")
		}, wantErr: "多餘檔案"},
		{name: "檔案換成 symlink", mutate: func(t *testing.T, dir string) {
			target := filepath.Join(filepath.Dir(dir), "outside")
			writeTestFileReplace(t, target, "alpha")
			if err := os.Remove(filepath.Join(dir, "a.txt")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, filepath.Join(dir, "a.txt")); err != nil {
				t.Fatal(err)
			}
		}, wantErr: "symlink"},
		{name: "manifest 執行期間變動", mutate: func(t *testing.T, dir string) {
			if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(`{"version":"`+version+`"}`), 0o600); err != nil {
				t.Fatal(err)
			}
		}, wantErr: "缺少檔案清單"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, version)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			writeTestManifest(t, dir, version, map[string]string{
				"a.txt":       "alpha",
				"nested/b.md": "beta",
			})
			expected, _, err := resolveFrozenWorkspace(root, "", version)
			if err != nil {
				t.Fatalf("解析完整工作區: %v", err)
			}
			tc.mutate(t, dir)
			_, manifest, err := resolveFrozenWorkspace(root, "", version)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("完整工作區應通過: %v", err)
				}
				if err := verifyWorkspaceManifest(expected, manifest); err != nil {
					t.Fatalf("完整工作區驗證失敗: %v", err)
				}
				return
			}
			if err != nil && !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("錯誤應包含 %q: %v", tc.wantErr, err)
			}
			if err == nil {
				if err := verifyWorkspaceManifest(expected, manifest); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("執行期間驗證應包含 %q, got %v", tc.wantErr, err)
				}
			}
		})
	}
}

func writeTestFileReplace(t *testing.T, path, content string) {
	t.Helper()
	if err := os.Chmod(path, 0o600); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o400); err != nil {
		t.Fatal(err)
	}
}

type testWorkerServer struct {
	cancel   context.CancelFunc
	finished chan struct{}
	err      error
}

func startTestWorker(t *testing.T, env *testWorkerEnv, rt workerServerRuntime) *testWorkerServer {
	t.Helper()
	if rt.peerIdentity == nil {
		rt.peerIdentity = func(*net.UnixConn) (Peer, error) {
			return Peer{UID: env.serviceUID}, nil
		}
	}
	if rt.runner == nil {
		rt.runner = &fakeProcessRunner{}
	}
	if rt.loginRunner == nil {
		rt.loginRunner = &fakeLoginRunner{}
	}
	if rt.clock == nil {
		rt.clock = newFakeClock()
	}

	ctx, cancel := context.WithCancel(context.Background())
	srv := &testWorkerServer{cancel: cancel, finished: make(chan struct{})}
	go func() {
		srv.err = serveWorkerWithRuntime(ctx, env.listener, env.identity, env.serviceUID, env.claudeBin, env.workspaceRoot, rt)
		close(srv.finished)
	}()
	t.Cleanup(func() {
		cancel()
		_ = env.listener.Close()
		select {
		case <-srv.finished:
		case <-time.After(10 * time.Second):
			t.Errorf("worker server 未在時限內結束")
		}
	})
	return srv
}

func (s *testWorkerServer) wait(t *testing.T, timeout time.Duration) error {
	t.Helper()
	select {
	case <-s.finished:
		return s.err
	case <-time.After(timeout):
		t.Fatalf("worker server 未在 %s 內結束", timeout)
		return nil
	}
}

func newTestWorkerClient(env *testWorkerEnv, accounts Accounts) *workerClient {
	return newWorkerClient(accounts, env.serviceUID, "m1-test", workerClientRuntime{
		peerIdentity: func(*net.UnixConn) (Peer, error) {
			return Peer{UID: env.identity.UID}, nil
		},
		dialTimeout:   2 * time.Second,
		retryInterval: 5 * time.Millisecond,
		newID:         protocol.NewID,
	})
}

func TestWorkerRejectsWrongPeer(t *testing.T) {
	t.Run("client 拒絕非成員 uid", func(t *testing.T) {
		env := newTestWorkerEnv(t)
		accepted := make(chan error, 1)
		go func() {
			conn, err := env.listener.AcceptUnix()
			if err != nil {
				accepted <- err
				return
			}
			defer conn.Close()
			var raw json.RawMessage
			accepted <- ReadFrame(conn, &raw)
		}()

		client := newWorkerClient(&fakeWorkerAccounts{}, env.serviceUID, "m1-test", workerClientRuntime{
			peerIdentity: func(*net.UnixConn) (Peer, error) {
				return Peer{UID: env.identity.UID + 1}, nil
			},
			dialTimeout:   2 * time.Second,
			retryInterval: 5 * time.Millisecond,
			newID:         protocol.NewID,
		})
		if _, err := client.Status(context.Background(), env.identity); err == nil {
			t.Fatal("對端 uid 不符時應回錯")
		} else {
			var pe *protocol.Error
			if !errors.As(err, &pe) || pe.Code != "worker_unavailable" {
				t.Fatalf("錯誤 = %v，預期 worker_unavailable", err)
			}
		}
		select {
		case readErr := <-accepted:
			if readErr == nil {
				t.Fatal("client 不應送出任何 frame")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("等待對端關閉逾時")
		}
	})

	t.Run("server 拒絕非 _alca 對端且不啟程序", func(t *testing.T) {
		env := newTestWorkerEnv(t)
		env.makeWorkspace(t, "ver_1")
		runner := &fakeProcessRunner{}
		startTestWorker(t, env, workerServerRuntime{
			peerIdentity: func(*net.UnixConn) (Peer, error) {
				return Peer{UID: env.serviceUID + 1}, nil
			},
			runner:      runner,
			loginRunner: &fakeLoginRunner{},
			clock:       newFakeClock(),
		})

		conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: env.socket, Net: "unix"})
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		defer conn.Close()

		params, err := json.Marshal(workerStartParams{
			RunID:            "run_1",
			AttemptID:        "att_1",
			InputSnapshotID:  "snap_1",
			WorkspaceVersion: "ver_1",
			ManifestSHA256:   strings.Repeat("a", 64),
			Model:            "claude-sonnet-4-5",
		})
		if err != nil {
			t.Fatalf("序列化參數: %v", err)
		}
		// server 可能在收到 frame 前就因對端 uid 不符而關閉連線。
		_ = WriteFrame(conn, rpc.Request{ID: "req_1", Method: string(rpc.MethodWorkerStart), Params: params})
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		var raw json.RawMessage
		if err := ReadFrame(conn, &raw); err == nil {
			t.Fatalf("不應收到回應: %s", raw)
		}
		if runner.startCount() != 0 {
			t.Fatalf("不應啟動任何程序，實際 %d", runner.startCount())
		}
	})
}

func TestAttemptReplayConflict(t *testing.T) {
	env := newTestWorkerEnv(t)
	const version = "ver_1"
	workspaceDir := env.makeWorkspace(t, version)
	runner := &fakeProcessRunner{}
	startTestWorker(t, env, workerServerRuntime{
		peerIdentity: func(*net.UnixConn) (Peer, error) {
			return Peer{UID: env.serviceUID}, nil
		},
		runner:      runner,
		loginRunner: &fakeLoginRunner{},
		clock:       newFakeClock(),
	})
	client := newTestWorkerClient(env, &fakeWorkerAccounts{})

	spec := SpawnSpec{
		Member:           env.identity,
		RunID:            "run_1",
		AttemptID:        "att_1",
		InputSnapshotID:  "snap_1",
		WorkspaceVersion: version,
		ManifestSHA256:   testManifestHash(t, workspaceDir),
		Bundle: protocol.Bundle{
			InstructionFiles: map[string][]byte{"CLAUDE.md": []byte("平台規則：只讀")},
			AppendPrompt:     "補充規則",
			Input:            []protocol.InputPart{{Kind: "text", Text: "請回答 OK"}},
		},
		Model: "claude-sonnet-4-5",
		Token: []byte("oauth-token-1234567890"),
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	first, err := client.Spawn(ctx, spec)
	if err != nil {
		t.Fatalf("第一次 Spawn: %v", err)
	}
	second, err := client.Spawn(ctx, spec)
	if err != nil {
		t.Fatalf("重送 Spawn: %v", err)
	}
	if got := runner.startCount(); got != 1 {
		t.Fatalf("同 fingerprint 重送不應重開程序，實際啟動 %d 次", got)
	}

	started := runner.lastStart()
	if started.Path != env.claudeBin {
		t.Fatalf("執行檔 = %q，預期 %q", started.Path, env.claudeBin)
	}
	if started.Dir != workspaceDir {
		t.Fatalf("工作目錄 = %q，預期 %q", started.Dir, workspaceDir)
	}
	envMap := map[string]string{}
	for _, kv := range started.Env {
		parts := strings.SplitN(kv, "=", 2)
		if len(parts) == 2 {
			envMap[parts[0]] = parts[1]
		}
	}
	if envMap["HOME"] != env.home {
		t.Fatalf("HOME = %q，預期 %q", envMap["HOME"], env.home)
	}
	if envMap["CLAUDE_CONFIG_DIR"] != filepath.Join(env.home, ".claude") {
		t.Fatalf("CLAUDE_CONFIG_DIR = %q", envMap["CLAUDE_CONFIG_DIR"])
	}
	if envMap["CLAUDE_CODE_OAUTH_TOKEN"] != string(spec.Token) {
		t.Fatal("引擎環境未帶入 token")
	}
	joinedArgs := strings.Join(started.Args, "\x00")
	for _, want := range []string{
		"--permission-mode\x00dontAsk",
		"--allowedTools\x00Read,Grep,Glob",
		"--restricted",
		"--strict-mcp-config",
		"--model\x00claude-sonnet-4-5",
		"--append-system-prompt\x00平台規則：只讀\n\n補充規則",
	} {
		if !strings.Contains(joinedArgs, want) {
			t.Fatalf("args 缺少 %q: %v", want, started.Args)
		}
	}
	for _, forbidden := range []string{"--mcp-config", "--settings", "--permission-prompt-tool"} {
		if strings.Contains(joinedArgs, forbidden) {
			t.Fatalf("M1 不應帶 %s: %v", forbidden, started.Args)
		}
	}
	if !strings.Contains(string(started.Stdin), "請回答 OK") {
		t.Fatalf("stdin 未包含輸入: %s", started.Stdin)
	}

	bundlePath := filepath.Join(env.home, ".alca", "runs", "run_1", "att_1", "CLAUDE.md")
	data, err := os.ReadFile(bundlePath)
	if err != nil {
		t.Fatalf("讀取私有 bundle: %v", err)
	}
	if string(data) != "平台規則：只讀" {
		t.Fatalf("bundle 內容 = %q", data)
	}
	info, err := os.Stat(bundlePath)
	if err != nil {
		t.Fatalf("stat bundle: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("bundle 權限 = %o，預期 0600", info.Mode().Perm())
	}
	dirInfo, err := os.Stat(filepath.Dir(bundlePath))
	if err != nil {
		t.Fatalf("stat bundle 目錄: %v", err)
	}
	if dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("bundle 目錄權限 = %o，預期 0700", dirInfo.Mode().Perm())
	}

	conflictSpec := spec
	conflictSpec.Model = "claude-opus-4-1"
	if _, err := client.Spawn(ctx, conflictSpec); err == nil {
		t.Fatal("不同 fingerprint 應回 conflict")
	} else {
		var pe *protocol.Error
		if !errors.As(err, &pe) || pe.Code != "conflict" || pe.MessageKey != "errors.attempt_conflict" {
			t.Fatalf("錯誤 = %v，預期 conflict/errors.attempt_conflict", err)
		}
	}

	status, err := client.Status(ctx, env.identity)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if status.UserID != env.identity.UserID || status.Version == "" {
		t.Fatalf("Status = %+v", status)
	}
	if len(status.ActiveAttemptIDs) != 1 || status.ActiveAttemptIDs[0] != "att_1" {
		t.Fatalf("ActiveAttemptIDs = %v，預期 [att_1]", status.ActiveAttemptIDs)
	}

	if err := first.Cancel(ctx); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if err := second.Wait(ctx); err != nil {
		t.Fatalf("重播連線 Wait: %v", err)
	}
	if err := first.Wait(ctx); err != nil {
		t.Fatalf("原連線 Wait: %v", err)
	}
	select {
	case <-runner.process(0).stopCalled:
	default:
		t.Fatal("Cancel 應停止程序組")
	}

	third, err := client.Spawn(ctx, spec)
	if err != nil {
		t.Fatalf("完成後重送 Spawn: %v", err)
	}
	if err := third.Wait(ctx); err != nil {
		t.Fatalf("完成後重送 Wait: %v", err)
	}
	if got := runner.startCount(); got != 1 {
		t.Fatalf("完成後重送不應重開程序，實際 %d", got)
	}
}

func TestDisconnectStopsProcessGroup(t *testing.T) {
	t.Run("連線失效收回程序組", func(t *testing.T) {
		env := newTestWorkerEnv(t)
		env.makeWorkspace(t, "ver_1")
		runner := &fakeProcessRunner{}
		startTestWorker(t, env, workerServerRuntime{
			peerIdentity: func(*net.UnixConn) (Peer, error) {
				return Peer{UID: env.serviceUID}, nil
			},
			runner:      runner,
			loginRunner: &fakeLoginRunner{},
			clock:       newFakeClock(),
		})
		client := newTestWorkerClient(env, &fakeWorkerAccounts{})
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		proc, err := client.Spawn(ctx, SpawnSpec{
			Member:           env.identity,
			RunID:            "run_1",
			AttemptID:        "att_1",
			InputSnapshotID:  "snap_1",
			WorkspaceVersion: "ver_1",
			ManifestSHA256:   testManifestHash(t, filepath.Join(env.workspaceRoot, "ver_1")),
			Model:            "claude-sonnet-4-5",
		})
		if err != nil {
			t.Fatalf("Spawn: %v", err)
		}
		wpc, ok := proc.(*workerProcessClient)
		if !ok {
			t.Fatalf("Process 型別 = %T", proc)
		}
		if err := wpc.conn.Close(); err != nil {
			t.Fatalf("關閉 coordinator 連線: %v", err)
		}
		select {
		case <-runner.process(0).stopCalled:
		case <-time.After(2 * time.Second):
			t.Fatal("連線失效後應停止程序組")
		}
		_ = proc.Wait(ctx)

		if err := client.StopAttempt(ctx, env.identity, "run_1", "att_1"); err != nil {
			t.Fatalf("已確認停止的 attempt 重送 cancel 應成功: %v", err)
		}
	})

	t.Run("取消未確認不可回成功", func(t *testing.T) {
		env := newTestWorkerEnv(t)
		env.makeWorkspace(t, "ver_1")
		runner := &fakeProcessRunner{stopErr: errWorkerStopUnconfirmed}
		startTestWorker(t, env, workerServerRuntime{
			peerIdentity: func(*net.UnixConn) (Peer, error) {
				return Peer{UID: env.serviceUID}, nil
			},
			runner:      runner,
			loginRunner: &fakeLoginRunner{},
			clock:       newFakeClock(),
		})
		client := newTestWorkerClient(env, &fakeWorkerAccounts{})
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		proc, err := client.Spawn(ctx, SpawnSpec{
			Member:           env.identity,
			RunID:            "run_1",
			AttemptID:        "att_1",
			InputSnapshotID:  "snap_1",
			WorkspaceVersion: "ver_1",
			ManifestSHA256:   testManifestHash(t, filepath.Join(env.workspaceRoot, "ver_1")),
			Model:            "claude-sonnet-4-5",
		})
		if err != nil {
			t.Fatalf("Spawn: %v", err)
		}
		err = proc.Cancel(ctx)
		if err == nil {
			t.Fatal("Stop 未確認時 Cancel 不應成功")
		}
		var pe *protocol.Error
		if !errors.As(err, &pe) || pe.Code != "worker_unavailable" || pe.MessageKey != "errors.worker_stop_unconfirmed" {
			t.Fatalf("錯誤 = %v，預期 worker_unavailable/errors.worker_stop_unconfirmed", err)
		}
		runner.process(0).finish()
		_ = proc.Wait(ctx)
	})
}

func TestIdleWorkerExits(t *testing.T) {
	t.Run("無活動 120 秒後退出並被活動重置", func(t *testing.T) {
		env := newTestWorkerEnv(t)
		clock := newFakeClock()
		srv := startTestWorker(t, env, workerServerRuntime{
			peerIdentity: func(*net.UnixConn) (Peer, error) {
				return Peer{UID: env.serviceUID}, nil
			},
			runner:      &fakeProcessRunner{},
			loginRunner: &fakeLoginRunner{},
			clock:       clock,
			idleTimeout: 120 * time.Second,
		})
		client := newTestWorkerClient(env, &fakeWorkerAccounts{})
		ctx := context.Background()

		if _, err := client.Status(ctx, env.identity); err != nil {
			t.Fatalf("Status: %v", err)
		}
		clock.Advance(100 * time.Second)
		select {
		case <-srv.finished:
			t.Fatal("未滿 120 秒不應退出")
		default:
		}
		if _, err := client.Status(ctx, env.identity); err != nil {
			t.Fatalf("第二次 Status: %v", err)
		}
		clock.Advance(100 * time.Second)
		select {
		case <-srv.finished:
			t.Fatal("活動後未滿 120 秒不應退出")
		default:
		}
		clock.Advance(25 * time.Second)
		if err := srv.wait(t, 2*time.Second); err != nil {
			t.Fatalf("idle 退出應回 nil，實際 %v", err)
		}
	})

	t.Run("active attempt 阻止閒置退出", func(t *testing.T) {
		env := newTestWorkerEnv(t)
		env.makeWorkspace(t, "ver_1")
		clock := newFakeClock()
		srv := startTestWorker(t, env, workerServerRuntime{
			peerIdentity: func(*net.UnixConn) (Peer, error) {
				return Peer{UID: env.serviceUID}, nil
			},
			runner:      &fakeProcessRunner{},
			loginRunner: &fakeLoginRunner{},
			clock:       clock,
			idleTimeout: 120 * time.Second,
		})
		client := newTestWorkerClient(env, &fakeWorkerAccounts{})
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		proc, err := client.Spawn(ctx, SpawnSpec{
			Member:           env.identity,
			RunID:            "run_1",
			AttemptID:        "att_1",
			InputSnapshotID:  "snap_1",
			WorkspaceVersion: "ver_1",
			ManifestSHA256:   testManifestHash(t, filepath.Join(env.workspaceRoot, "ver_1")),
			Model:            "claude-sonnet-4-5",
		})
		if err != nil {
			t.Fatalf("Spawn: %v", err)
		}
		clock.Advance(300 * time.Second)
		select {
		case <-srv.finished:
			t.Fatal("有 active attempt 時不應退出")
		default:
		}
		if err := proc.Cancel(ctx); err != nil {
			t.Fatalf("Cancel: %v", err)
		}
		clock.Advance(119 * time.Second)
		select {
		case <-srv.finished:
			t.Fatal("取消後未滿 120 秒不應退出")
		default:
		}
		clock.Advance(2 * time.Second)
		if err := srv.wait(t, 2*time.Second); err != nil {
			t.Fatalf("idle 退出應回 nil，實際 %v", err)
		}
	})

	t.Run("pending login 算活動", func(t *testing.T) {
		env := newTestWorkerEnv(t)
		clock := newFakeClock()
		const token = "sk-ant-oat01-IDLE123456789"
		loginRunner := &fakeLoginRunner{
			startFn: func(loginSpec) (loginProcess, error) {
				proc := newFakeLoginProcess()
				go func() {
					proc.out <- []byte("https://claude.ai/oauth/authorize?code=abc\r\nPaste code: ")
					<-proc.writes
					proc.out <- []byte("\r\n" + token + "\r\n")
					proc.finish()
				}()
				return proc, nil
			},
		}
		srv := startTestWorker(t, env, workerServerRuntime{
			peerIdentity: func(*net.UnixConn) (Peer, error) {
				return Peer{UID: env.serviceUID}, nil
			},
			runner:      &fakeProcessRunner{},
			loginRunner: loginRunner,
			clock:       clock,
			idleTimeout: 120 * time.Second,
		})
		client := newTestWorkerClient(env, &fakeWorkerAccounts{})
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		flow, err := client.StartLogin(ctx, env.identity, "claude")
		if err != nil {
			t.Fatalf("StartLogin: %v", err)
		}
		defer flow.Close()
		if _, err := flow.URL(ctx); err != nil {
			t.Fatalf("URL: %v", err)
		}
		clock.Advance(300 * time.Second)
		select {
		case <-srv.finished:
			t.Fatal("有 pending login 時不應退出")
		default:
		}
		got, err := flow.Complete(ctx, "code-1")
		if err != nil {
			t.Fatalf("Complete: %v", err)
		}
		if string(got) != token {
			t.Fatalf("token = %q，預期 %q", got, token)
		}
		zeroBytes(got)
		clock.Advance(119 * time.Second)
		select {
		case <-srv.finished:
			t.Fatal("login 完成後未滿 120 秒不應退出")
		default:
		}
		clock.Advance(2 * time.Second)
		if err := srv.wait(t, 2*time.Second); err != nil {
			t.Fatalf("idle 退出應回 nil，實際 %v", err)
		}
	})
}

func TestLoginUsesOwnHomeAndRedactsToken(t *testing.T) {
	const (
		loginCode = "user-code-123"
		token     = "sk-ant-oat01-SECRETTOKEN123456"
	)
	env := newTestWorkerEnv(t)
	loginProc := newFakeLoginProcess()
	loginRunner := &fakeLoginRunner{
		startFn: func(loginSpec) (loginProcess, error) {
			go func() {
				loginProc.out <- []byte("\x1b[32mOpen\x1b[0m https://claude.ai/oauth/authorize?code=abc&state=xyz\r\nPaste code: ")
				written := <-loginProc.writes
				if !strings.Contains(written, loginCode) {
					loginProc.out <- []byte("bad code\r\n")
					loginProc.finish()
					return
				}
				loginProc.out <- []byte("\r\nYour OAuth token: \x1b[1m" + token + "\x1b[0m\r\n")
				loginProc.finish()
			}()
			return loginProc, nil
		},
	}
	startTestWorker(t, env, workerServerRuntime{
		peerIdentity: func(*net.UnixConn) (Peer, error) {
			return Peer{UID: env.serviceUID}, nil
		},
		runner:      &fakeProcessRunner{},
		loginRunner: loginRunner,
		clock:       newFakeClock(),
	})
	client := newTestWorkerClient(env, &fakeWorkerAccounts{})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	flow, err := client.StartLogin(ctx, env.identity, "claude")
	if err != nil {
		t.Fatalf("StartLogin: %v", err)
	}
	defer flow.Close()
	gotURL, err := flow.URL(ctx)
	if err != nil {
		t.Fatalf("URL: %v", err)
	}
	if gotURL != "https://claude.ai/oauth/authorize?code=abc&state=xyz" {
		t.Fatalf("URL = %q", gotURL)
	}
	gotToken, err := flow.Complete(ctx, loginCode)
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if string(gotToken) != token {
		t.Fatalf("token = %q，預期 %q", gotToken, token)
	}
	zeroBytes(gotToken)

	spec := loginRunner.lastSpec()
	if spec.Path != env.claudeBin {
		t.Fatalf("登入執行檔 = %q，預期 %q", spec.Path, env.claudeBin)
	}
	if len(spec.Args) != 1 || spec.Args[0] != "setup-token" {
		t.Fatalf("登入參數 = %v，預期只執行 setup-token", spec.Args)
	}
	if spec.Dir != env.home {
		t.Fatalf("登入工作目錄 = %q，預期 %q", spec.Dir, env.home)
	}
	wantEnv := map[string]string{
		"PATH":              defaultWorkerPath,
		"HOME":              env.home,
		"CLAUDE_CONFIG_DIR": filepath.Join(env.home, ".claude"),
	}
	if len(spec.Env) != len(wantEnv) {
		t.Fatalf("登入環境應只有 PATH/HOME/CLAUDE_CONFIG_DIR，實際 %v", spec.Env)
	}
	for _, kv := range spec.Env {
		parts := strings.SplitN(kv, "=", 2)
		if len(parts) != 2 || wantEnv[parts[0]] != parts[1] {
			t.Fatalf("登入環境不符: %v", spec.Env)
		}
	}

	err = filepath.WalkDir(env.home, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(data), token) || strings.Contains(string(data), loginCode) {
			t.Errorf("檔案 %s 含有機密內容", path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("掃描家目錄: %v", err)
	}

	redacted := redactSecrets("failed with "+token+" and Bearer abcdef.ghijkl", token)
	if strings.Contains(redacted, token) || strings.Contains(redacted, "abcdef.ghijkl") {
		t.Fatalf("redactSecrets 未遮蔽機密: %q", redacted)
	}

	t.Run("同一 login_id 重送回原狀態", func(t *testing.T) {
		env := newTestWorkerEnv(t)
		const replayToken = "sk-ant-oat01-REPLAY123456789"
		runner := &fakeLoginRunner{
			startFn: func(loginSpec) (loginProcess, error) {
				proc := newFakeLoginProcess()
				go func() {
					proc.out <- []byte("https://claude.ai/oauth/authorize?code=replay\r\nPaste code: ")
					<-proc.writes
					proc.out <- []byte("\r\n" + replayToken + "\r\n")
					proc.finish()
				}()
				return proc, nil
			},
		}
		startTestWorker(t, env, workerServerRuntime{
			peerIdentity: func(*net.UnixConn) (Peer, error) {
				return Peer{UID: env.serviceUID}, nil
			},
			runner:      &fakeProcessRunner{},
			loginRunner: runner,
			clock:       newFakeClock(),
		})

		conn1, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: env.socket, Net: "unix"})
		if err != nil {
			t.Fatalf("dial 1: %v", err)
		}
		defer conn1.Close()
		conn2, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: env.socket, Net: "unix"})
		if err != nil {
			t.Fatalf("dial 2: %v", err)
		}
		defer conn2.Close()

		params, err := json.Marshal(workerLoginParams{Engine: "claude", LoginID: "login_replay"})
		if err != nil {
			t.Fatalf("序列化 login 參數: %v", err)
		}
		for i, conn := range []*net.UnixConn{conn1, conn2} {
			req := rpc.Request{ID: "req_" + string(rune('1'+i)), Method: string(rpc.MethodWorkerLogin), Params: params}
			if err := WriteFrame(conn, req); err != nil {
				t.Fatalf("寫入 login 請求 %d: %v", i, err)
			}
			frame := readServerFrame(t, conn)
			if frame.Kind != rpc.FrameLogin || frame.Login == nil || frame.Login.URL == "" {
				t.Fatalf("連線 %d 未收到授權網址: %+v", i, frame)
			}
		}
		if got := runner.startCount(); got != 1 {
			t.Fatalf("同一 login_id 重送不應重開 PTY，實際 %d", got)
		}

		codeRaw, err := json.Marshal(workerLoginCodeParams{LoginID: "login_replay", Code: "code-replay"})
		if err != nil {
			t.Fatalf("序列化 login_code: %v", err)
		}
		if err := WriteFrame(conn1, rpc.Frame{Kind: rpc.FrameLoginCode, Raw: codeRaw}); err != nil {
			t.Fatalf("寫入 login_code: %v", err)
		}
		for i, conn := range []*net.UnixConn{conn1, conn2} {
			frame := readServerFrame(t, conn)
			if frame.Kind != rpc.FrameResponse || frame.Response == nil || frame.Response.Error != nil {
				t.Fatalf("連線 %d 回應 = %+v", i, frame)
			}
			var result workerLoginResult
			if err := json.Unmarshal(frame.Response.Result, &result); err != nil {
				t.Fatalf("解析 login 結果: %v", err)
			}
			if result.State != "completed" || string(result.Token) != replayToken {
				t.Fatalf("連線 %d login 結果 = %+v", i, result)
			}
			zeroBytes(result.Token)
		}
	})

	t.Run("登入失敗不洩漏 PTY 內容", func(t *testing.T) {
		env := newTestWorkerEnv(t)
		runner := &fakeLoginRunner{
			startFn: func(loginSpec) (loginProcess, error) {
				proc := newFakeLoginProcess()
				go func() {
					proc.out <- []byte("https://claude.ai/oauth/authorize?code=bad\r\nPaste code: ")
					<-proc.writes
					proc.out <- []byte("fatal: Bearer supersecretvalue123\r\n")
					proc.finish()
				}()
				return proc, nil
			},
		}
		startTestWorker(t, env, workerServerRuntime{
			peerIdentity: func(*net.UnixConn) (Peer, error) {
				return Peer{UID: env.serviceUID}, nil
			},
			runner:      &fakeProcessRunner{},
			loginRunner: runner,
			clock:       newFakeClock(),
		})
		client := newTestWorkerClient(env, &fakeWorkerAccounts{})
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		flow, err := client.StartLogin(ctx, env.identity, "claude")
		if err != nil {
			t.Fatalf("StartLogin: %v", err)
		}
		defer flow.Close()
		if _, err := flow.URL(ctx); err != nil {
			t.Fatalf("URL: %v", err)
		}
		_, err = flow.Complete(ctx, "bad-code")
		if err == nil {
			t.Fatal("登入失敗應回錯")
		}
		if strings.Contains(err.Error(), "supersecretvalue123") || strings.Contains(err.Error(), "fatal") {
			t.Fatalf("錯誤訊息洩漏 PTY 內容: %v", err)
		}
		var pe *protocol.Error
		if !errors.As(err, &pe) || pe.Code != "invalid_request" || pe.MessageKey != "errors.login_failed" {
			t.Fatalf("錯誤 = %v，預期 invalid_request/errors.login_failed", err)
		}
	})
}

func readServerFrame(t *testing.T, conn *net.UnixConn) rpc.Frame {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	defer func() { _ = conn.SetReadDeadline(time.Time{}) }()
	var frame rpc.Frame
	if err := ReadFrame(conn, &frame); err != nil {
		t.Fatalf("讀取 frame: %v", err)
	}
	return frame
}

func testManifestHash(t *testing.T, dir string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
