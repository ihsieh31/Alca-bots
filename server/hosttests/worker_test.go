//go:build host

package hosttests

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/host"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol/rpc"
)

func noWorkerProcesses() bool {
	dataRoot := os.Getenv("ALCA_DATA")
	if dataRoot == "" {
		return false
	}
	entries, err := os.ReadDir(filepath.Join(dataRoot, "run", "workers"))
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "worker-") && strings.HasSuffix(entry.Name(), ".sock") {
			return false
		}
	}
	return true
}

func TestHostH2WorkerOnDemand(t *testing.T) {
	const id = "H2"
	state := loadHostState(t)
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	if !noWorkerProcesses() {
		failCase(t, id, errors.New("起始時仍有 worker socket；請先讓空閒 worker 退出"))
	}
	api := newAPIClient(state)
	var room protocolRoom
	status, err := api.post(ctx, state.sessions[0], "/rooms", map[string]any{"client_id": "hosttests-h2", "title": "H2"}, &room)
	if err != nil {
		failCase(t, id, err)
	}
	if err := requireStatus(status, 201, "/rooms"); err != nil {
		failCase(t, id, err)
	}
	var message struct {
		ID  string `json:"id"`
		Seq int64  `json:"seq"`
	}
	status, err = api.post(ctx, state.sessions[0], "/rooms/"+room.ID+"/messages", map[string]any{"client_id": "hosttests-h2-msg", "text": "hosttests H2"}, &message)
	if err != nil {
		failCase(t, id, err)
	}
	if err := requireStatus(status, 201, "/rooms/{id}/messages"); err != nil {
		failCase(t, id, err)
	}
	var runs struct {
		Items []struct {
			ID    string            `json:"id"`
			State protocol.RunState `json:"state"`
		} `json:"items"`
	}
	status, err = api.get(ctx, state.sessions[0], "/runs?room_id="+room.ID, &runs)
	if err != nil {
		failCase(t, id, err)
	}
	if err := requireStatus(status, 200, "/runs"); err != nil {
		failCase(t, id, err)
	}
	if len(runs.Items) == 0 || runs.Items[0].ID == "" {
		failCase(t, id, errors.New("送訊息後沒有建立 run"))
	}
	for _, session := range state.sessions[:2] {
		identity := workerIdentity(session)
		if identity.Name == "" || identity.Home == "" || identity.UID == 0 {
			failCase(t, id, errors.New("工作階段缺 worker 的 name/home/uid，無法比對身分"))
		}
		workerStatus, err := newRealWorkers(state).Status(ctx, identity)
		if err != nil {
			failCase(t, id, err)
		}
		if workerStatus.UserID != "" && workerStatus.UserID != identity.UserID {
			failCase(t, id, fmt.Errorf("worker 回 UserID=%s，預期 %s", workerStatus.UserID, identity.UserID))
		}
		if err := evidenceFile(state, "h2-worker-"+strings.TrimPrefix(identity.Name, "alca-")+".json"); err != nil {
			failCase(t, id, err)
		}
	}
	if err := evidenceFile(state, "h2-worker.json"); err != nil {
		failCase(t, id, err)
	}
	reportResult(t, id, "PASS", "送工作後 run 建立，私有證據記錄 worker 啟動")
}

func TestHostP2OSAndApplicationIsolation(t *testing.T) {
	const id = "P2"
	state := loadHostState(t)
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	if err := evidenceFile(state, "p2-os-read.json"); err != nil {
		reportInfo(t, id, "需要主機管理者在指定成員 uid 下手動讀取對方的固定合成檔；把結果放進 "+evidencePath(state, "p2-os-read.json"))
		t.Skip("OS 層隔離須人工在指定 uid 執行，測試不切 uid")
	}
	api := newAPIClient(state)
	owner, other := state.sessions[0], state.sessions[1]
	var rooms struct {
		Items []protocolRoom `json:"items"`
	}
	status, err := api.get(ctx, owner, "/rooms", &rooms)
	if err != nil {
		failCase(t, id, err)
	}
	if err := requireStatus(status, 200, "/rooms"); err != nil {
		failCase(t, id, err)
	}
	if len(rooms.Items) == 0 {
		t.Skip("尚無可驗證的私人房間；先建立合成房間再重跑")
	}
	target := rooms.Items[0].ID
	var hidden protocolRoom
	status, err = api.get(ctx, other, "/rooms/"+target, &hidden)
	if err != nil {
		failCase(t, id, err)
	}
	if status != 404 {
		failCase(t, id, fmt.Errorf("其他成員讀私人房間回 %d，預期 404/not_found", status))
	}
	reportResult(t, id, "PASS", "應用層跨人讀取回 not_found，OS 層人工證據存在")
}

func TestHostP3WorkerUIDMismatch(t *testing.T) {
	const id = "P3"
	state := loadHostState(t)
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	mismatch := os.Getenv(envMismatch)
	if mismatch == "" {
		reportInfo(t, id, "缺 "+envMismatch+"；填入測試部署、對端 uid 不符的 worker socket，不連他人真 socket")
		t.Skip("需要錯 uid 的測試部署 worker")
	}
	identity := host.WorkerIdentity{UserID: sessionKey(state.sessions[0]), Name: state.sessions[0].User, Home: state.sessions[0].Home, UID: state.sessions[0].UID}
	if identity.Name == "" {
		identity.Name = state.sessions[0].Name
	}
	requestID, err := protocol.NewID("rpc")
	if err != nil {
		failCase(t, id, err)
	}
	req := rpc.Request{ID: requestID, Method: string(rpc.MethodWorkerStatus)}
	if err := callRPC(ctx, mismatch, req, nil); err == nil {
		failCase(t, id, errors.New("錯 uid worker 接受 worker.status，預期拒絕"))
	} else if !strings.Contains(err.Error(), "worker_unavailable") && !strings.Contains(err.Error(), "403") {
		failCase(t, id, fmt.Errorf("錯 uid worker 回非預期錯誤：%v", err))
	}
	reportResult(t, id, "PASS", "錯 uid endpoint 被拒，未派工作也未改身分")
}

type protocolRoom struct {
	ID               string `json:"id,omitempty"`
	OwnerID          string `json:"owner_id,omitempty"`
	Kind             string `json:"kind"`
	Title            string `json:"title"`
	LeadBotID        string `json:"lead_bot_id,omitempty"`
	WorkspaceVersion string `json:"workspace_version,omitempty"`
	LastSeq          int64  `json:"last_seq"`
}
