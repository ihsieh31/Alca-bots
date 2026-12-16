package host

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

func TestWorkerIdentityLayoutSingleSource(t *testing.T) {
	dataRoot := filepath.Join(t.TempDir(), "AlcaData")
	identity, err := WorkerIdentityFor(dataRoot, "usr_alice", "alca-alice", 501)
	if err != nil {
		t.Fatalf("WorkerIdentityFor: %v", err)
	}
	wantHome := filepath.Join(dataRoot, "homes", "alice")
	if identity.UserID != "usr_alice" || identity.Name != "alca-alice" || identity.UID != 501 || identity.Home != wantHome {
		t.Fatalf("WorkerIdentity = %+v，預期家目錄 %q", identity, wantHome)
	}

	home, err := MemberHome(dataRoot, "alice")
	if err != nil || home != wantHome {
		t.Fatalf("MemberHome = (%q, %v)，預期 %q", home, err, wantHome)
	}
	wantSocket := filepath.Join(dataRoot, "run", "workers", "alice", "worker.sock")
	socket, err := MemberWorkerSocket(dataRoot, "alca-alice")
	if err != nil || socket != wantSocket {
		t.Fatalf("MemberWorkerSocket = (%q, %v)，預期 %q", socket, err, wantSocket)
	}
	resolved, err := workerSocketPath(identity)
	if err != nil || resolved != wantSocket {
		t.Fatalf("workerSocketPath = (%q, %v)，預期 %q", resolved, err, wantSocket)
	}
}

func TestWorkerIdentityLayoutRejectsInvalidInput(t *testing.T) {
	validRoot := filepath.Join(t.TempDir(), "AlcaData")
	cases := []struct {
		name     string
		dataRoot string
		userID   string
		member   string
		uid      uint32
	}{
		{"缺少使用者 ID", validRoot, "", "alice", 501},
		{"uid 為零", validRoot, "usr_alice", "alice", 0},
		{"非法成員名稱", validRoot, "usr_alice", "../evil", 501},
		{"資料根目錄為空", "", "usr_alice", "alice", 501},
		{"資料根目錄為相對路徑", "data", "usr_alice", "alice", 501},
		{"資料根目錄為根目錄", string(filepath.Separator), "usr_alice", "alice", 501},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := WorkerIdentityFor(tc.dataRoot, tc.userID, tc.member, tc.uid)
			assertHostInvalidIdentity(t, err)
		})
	}
}

func TestWorkerSocketPathRejectsForeignHome(t *testing.T) {
	_, err := workerSocketPath(WorkerIdentity{
		UserID: "usr_alice",
		Name:   "alca-alice",
		Home:   filepath.Join(t.TempDir(), "not-home"),
		UID:    501,
	})
	assertHostInvalidIdentity(t, err)
}

func assertHostInvalidIdentity(t *testing.T, err error) {
	t.Helper()
	var protoErr *protocol.Error
	if !errors.As(err, &protoErr) || protoErr == nil {
		t.Fatalf("錯誤類型 = %T (%v)，預期 protocol.Error", err, err)
	}
	if protoErr.Code != "invalid_request" || protoErr.MessageKey != "errors.invalid_worker_identity" {
		t.Fatalf("錯誤 = %+v，預期 invalid_worker_identity", protoErr)
	}
}
