package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol/rpc"
)

func TestUnknownAttemptIsNotStopped(t *testing.T) {
	env := newTestWorkerEnv(t)
	startTestWorker(t, env, workerServerRuntime{})
	client := newTestWorkerClient(env, &fakeWorkerAccounts{})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second*3)
	defer cancel()
	if err := client.StopAttempt(ctx, env.identity, "run_unknown", "att_unknown"); err == nil {
		t.Fatal("沒有程序證據的 attempt 不得回 stopped")
	}
}

func TestWorkerBindsApplicationIdentity(t *testing.T) {
	env := newTestWorkerEnv(t)
	env.identity.UserID = ""
	startTestWorker(t, env, workerServerRuntime{})
	identity := env.identity
	identity.UserID = "usr_database_id"
	client := newTestWorkerClient(env, &fakeWorkerAccounts{})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second*3)
	defer cancel()
	status, err := client.Status(ctx, identity)
	if err != nil || status.UserID != identity.UserID {
		t.Fatalf("應綁定資料庫身分，status=%+v err=%v", status, err)
	}
	other := identity
	other.UserID = "usr_other"
	if _, err := client.Status(ctx, other); err == nil {
		t.Fatal("同一 worker 不得重新綁到其他應用身分")
	}
}

func TestWorkerRejectsTamperedWorkspaceBeforeSpawn(t *testing.T) {
	for _, manifestChanged := range []bool{false, true} {
		t.Run(map[bool]string{false: "內容變動", true: "整份 manifest 被替換"}[manifestChanged], func(t *testing.T) {
			env := newTestWorkerEnv(t)
			dir := env.makeWorkspace(t, "ver_1")
			raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
			if err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256(raw)
			writeTestFileReplace(t, filepath.Join(dir, "task.txt"), "NO")
			if manifestChanged {
				writeTestManifest(t, dir, "ver_1", map[string]string{"task.txt": "NO"})
			}
			runner := &fakeProcessRunner{}
			startTestWorker(t, env, workerServerRuntime{runner: runner})
			conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: env.socket, Net: "unix"})
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			params, _ := json.Marshal(map[string]any{"run_id": "run_1", "attempt_id": "att_1", "input_snapshot_id": "snap_1", "workspace_version": "ver_1", "manifest_sha256": hex.EncodeToString(sum[:]), "model": "claude-sonnet-4-5"})
			if err := WriteFrame(conn, rpc.Request{ID: "req_test", Method: string(rpc.MethodWorkerStart), Params: params}); err != nil {
				t.Fatal(err)
			}
			_ = conn.SetReadDeadline(time.Now().Add(time.Second * 3))
			var frame rpc.Frame
			if err := ReadFrame(conn, &frame); err != nil {
				t.Fatal(err)
			}
			if frame.Response == nil || frame.Response.Error == nil || runner.startCount() != 0 {
				t.Fatal("竄改的版本不得啟動引擎")
			}
		})
	}
}

func TestWorkerIntegrityWithoutSocket(t *testing.T) {
	for _, changedManifest := range []bool{false, true} {
		t.Run(map[bool]string{false: "內容", true: "manifest"}[changedManifest], func(t *testing.T) {
			home, err := os.MkdirTemp("/private/tmp", "alca-integrity-")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(home)
			dir := filepath.Join(home, ".alca/workspaces/ver_1")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			writeTestManifest(t, dir, "ver_1", map[string]string{"task.txt": "ok"})
			raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
			if err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256(raw)
			writeTestFileReplace(t, filepath.Join(dir, "task.txt"), "NO")
			if changedManifest {
				writeTestManifest(t, dir, "ver_1", map[string]string{"task.txt": "NO"})
			}
			runner := &fakeProcessRunner{}
			journal, err := openAttemptJournal(home)
			if err != nil {
				t.Fatal(err)
			}
			defer journal.root.Close()
			s := &workerServer{self: WorkerIdentity{Home: home}, workspaceRoot: filepath.Dir(dir), ctx: context.Background(), rt: workerServerRuntime{runner: runner}, journal: journal}
			err = s.startAttempt(&workerAttempt{}, workerStartParams{RunID: "run_1", AttemptID: "att_1", WorkspaceVersion: "ver_1", ManifestSHA256: hex.EncodeToString(sum[:])})
			if err == nil || runner.startCount() != 0 {
				t.Fatal("啟動前必須拒絕竄改")
			}
		})
	}
	s := &workerServer{}
	if err := s.stopKnownAttempt(attemptKey{"run_unknown", "att_unknown"}); err == nil {
		t.Fatal("未知 attempt 不得回 stopped")
	}
	if err := s.bindUser("usr_database_id"); err != nil {
		t.Fatal(err)
	}
	if s.userID() != "usr_database_id" {
		t.Fatal("必須保存資料庫身分")
	}
	if err := s.bindUser("usr_other"); err == nil {
		t.Fatal("不得換人")
	}
}

func TestRestartPreservesStoppedEvidenceAndRejectsPending(t *testing.T) {
	home, err := os.MkdirTemp("/private/tmp", "alca-state-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(home)
	j, err := openAttemptJournal(home)
	if err != nil {
		t.Fatal(err)
	}
	key := attemptKey{"run_1", "att_1"}
	if err := j.save(attemptRecord{RunID: key.runID, AttemptID: key.attemptID, Generation: "gen_1", Stopped: true}); err != nil {
		t.Fatal(err)
	}
	j.root.Close()
	j, err = openAttemptJournal(home)
	if err != nil {
		t.Fatal(err)
	}
	defer j.root.Close()
	records, err := j.recover()
	if err != nil {
		t.Fatal(err)
	}
	s := &workerServer{recovered: records}
	if err := s.stopKnownAttempt(key); err != nil {
		t.Fatalf("停止證據必須跨重啟保留：%v", err)
	}
	if err := s.stopKnownAttempt(attemptKey{"run_2", "att_2"}); err == nil {
		t.Fatal("缺證據不能回 stopped")
	}
	if err := j.save(attemptRecord{RunID: "run_2", AttemptID: "att_2", Generation: "gen_2"}); err != nil {
		t.Fatal(err)
	}
	if _, err := j.recover(); err == nil {
		t.Fatal("啟動意圖尚未保存 pid 的窗口必須拒絕續跑")
	}
}

func TestWorkerRejectsTamperingAtFinalization(t *testing.T) {
	home, err := os.MkdirTemp("/private/tmp", "alca-finalize-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(home)
	dir := filepath.Join(home, ".alca/workspaces/ver_1")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeTestManifest(t, dir, "ver_1", map[string]string{"task.txt": "ok"})
	j, err := openAttemptJournal(home)
	if err != nil {
		t.Fatal(err)
	}
	defer j.root.Close()
	rt := defaultWorkerServerRuntime()
	rt.runner = &fakeProcessRunner{}
	s := &workerServer{ctx: context.Background(), self: WorkerIdentity{Home: home}, workspaceRoot: filepath.Dir(dir), rt: rt, journal: j}
	a := &workerAttempt{key: attemptKey{"run_1", "att_1"}, done: make(chan struct{})}
	if err := s.startAttempt(a, workerStartParams{RunID: "run_1", AttemptID: "att_1", WorkspaceVersion: "ver_1", ManifestSHA256: testManifestHash(t, dir)}); err != nil {
		t.Fatal(err)
	}
	writeTestFileReplace(t, filepath.Join(dir, "task.txt"), "NO")
	a.proc.(*fakeProcess).finish()
	s.pumpAttempt(a)
	s.mu.Lock()
	if s.idleTimer != nil {
		s.idleTimer.Stop()
	}
	state := a.state
	s.mu.Unlock()
	if state != "failed" {
		t.Fatalf("竄改版本的回合必須失敗：%s", state)
	}
}
