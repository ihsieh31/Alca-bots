//go:build host

package host

import (
	"context"
	"os"
	"testing"
	"time"
)

// 使用真正的系統 sleep 程序驗證程序識別與回收，不偽造引擎 CLI。
func TestHostRestartReclaimsRecordedProcess(t *testing.T) {
	home, err := os.MkdirTemp("/private/tmp", "alca-reclaim-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(home)
	proc, err := (osProcessRunner{}).Start(context.Background(), processSpec{Path: "/bin/sleep", Args: []string{"60"}})
	if err != nil {
		t.Fatal(err)
	}
	defer proc.Stop()
	p := proc.(*osProcess)
	pid, started, err := p.identity()
	if err != nil {
		t.Fatal(err)
	}
	j, err := openAttemptJournal(home)
	if err != nil {
		t.Fatal(err)
	}
	r := attemptRecord{RunID: "run_1", AttemptID: "att_1", Generation: "gen_before_restart", PID: pid, Started: started}
	if err := j.save(r); err != nil {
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
	if !records[attemptKey{"run_1", "att_1"}].Stopped {
		t.Fatal("重啟必須保存收回證據")
	}
	if !waitProcessGroupGone(pid, time.Now()) {
		t.Fatal("舊程序組仍存活")
	}
}

func TestHostRecoveryNeverSignalsReusedPID(t *testing.T) {
	proc, err := (osProcessRunner{}).Start(context.Background(), processSpec{Path: "/bin/sleep", Args: []string{"60"}})
	if err != nil {
		t.Fatal(err)
	}
	defer proc.Stop()
	p := proc.(*osProcess)
	pid, started, err := p.identity()
	if err != nil {
		t.Fatal(err)
	}
	if err := reclaimAttempt(attemptRecord{PID: pid, Started: started + "-other-generation"}); err == nil {
		t.Fatal("無法證明停止不得成功")
	}
	current, err := processStartIdentity(pid)
	if err != nil || current != started {
		t.Fatal("啟動時間不符的 pid 不得被送訊號")
	}
}
