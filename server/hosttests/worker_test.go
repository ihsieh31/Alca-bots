//go:build host

package hosttests

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/host"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol/rpc"
)

// Observe the process table without contacting an RPC endpoint: the normal
// Status client would itself activate an idle worker and invalidate H2.
func memberWorkerUIDs(ctx context.Context) (map[string]uint32, error) {
	output, err := exec.CommandContext(ctx, "ps", "-axww", "-o", "uid=", "-o", "command=").Output()
	if err != nil {
		return nil, err
	}
	result := make(map[string]uint32)
	for _, line := range strings.Split(string(output), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 || filepath.Base(fields[1]) != "alcad" || fields[2] != "worker" {
			continue
		}
		for i := 3; i+1 < len(fields); i++ {
			if fields[i] != "-member" {
				continue
			}
			n, err := strconv.ParseUint(fields[0], 10, 32)
			if err != nil {
				return nil, err
			}
			if _, exists := result[fields[i+1]]; exists {
				return nil, errors.New("同一成員有多個 worker")
			}
			result[fields[i+1]] = uint32(n)
			break
		}
	}
	return result, nil
}

func TestHostH2WorkerOnDemand(t *testing.T) {
	const id = "H2"
	state := loadHostState(t)
	ctx, cancel := context.WithTimeout(context.Background(), 240*time.Second)
	defer cancel()
	workers, err := memberWorkerUIDs(ctx)
	if err != nil {
		failCase(t, id, err)
	}
	if len(workers) != 0 {
		failCase(t, id, errors.New("起始時已有成員 worker；請等閒置退出後再跑"))
	}

	identities := make(map[string]uint32)
	for _, session := range state.sessions[:2] {
		identity := workerIdentity(session)
		name := strings.TrimPrefix(identity.Name, "alca-")
		if name == "" || identity.UID == 0 || identity.UID == state.cfg.ServiceUID {
			failCase(t, id, errors.New("需要不同於 coordinator 的有效成員 uid"))
		}
		for _, uid := range identities {
			if uid == identity.UID {
				failCase(t, id, errors.New("需要兩個不同的成員 uid"))
			}
		}
		identities[name] = identity.UID
	}

	clientID := fmt.Sprintf("hosttests-h2-%d", time.Now().UnixNano())
	failures := make(chan error, 2)
	var dispatched sync.WaitGroup
	for i, session := range state.sessions[:2] {
		dispatched.Add(1)
		go func() {
			defer dispatched.Done()
			api := newAPIClient(state)
			var room protocolRoom
			status, err := api.post(ctx, session, "/rooms", map[string]any{"client_id": fmt.Sprintf("%s-%d-room", clientID, i), "title": "H2"}, &room)
			if err == nil {
				err = requireStatus(status, 201, "/rooms")
			}
			if err != nil {
				failures <- err
				return
			}
			status, err = api.post(ctx, session, "/rooms/"+room.ID+"/messages", map[string]any{"client_id": fmt.Sprintf("%s-%d-message", clientID, i), "text": "請用一句話回答：這是 H2 的合成測試。"}, nil)
			if err == nil {
				err = requireStatus(status, 201, "/rooms/{id}/messages")
			}
			failures <- err
		}()
	}
	dispatched.Wait()
	close(failures)
	for err := range failures {
		if err != nil {
			failCase(t, id, err)
		}
	}

	started := make(map[string]time.Time)
	deadline := time.Now().Add(60 * time.Second)
	for len(started) < 2 {
		workers, err = memberWorkerUIDs(ctx)
		if err != nil {
			failCase(t, id, err)
		}
		for name, uid := range workers {
			if want, ok := identities[name]; ok {
				if want != uid {
					failCase(t, id, errors.New("worker 的程序 uid 與成員帳號不符"))
				}
				if _, seen := started[name]; !seen {
					started[name] = time.Now()
				}
			}
		}
		if ctx.Err() != nil || time.Now().After(deadline) {
			failCase(t, id, errors.New("兩位成員未各自按需啟動 worker"))
		}
		if len(started) < 2 {
			time.Sleep(time.Second)
		}
	}
	for {
		workers, err = memberWorkerUIDs(ctx)
		if err != nil {
			failCase(t, id, err)
		}
		for name, since := range started {
			if _, exists := workers[name]; !exists && time.Since(since) < 115*time.Second {
				failCase(t, id, errors.New("worker 在預期的 120 秒閒置窗口前退出"))
			}
		}
		if len(workers) == 0 {
			break
		}
		if ctx.Err() != nil {
			failCase(t, id, errors.New("成員 worker 未在觀察時間內退出"))
		}
		time.Sleep(time.Second)
	}
	reportResult(t, id, "PASS", "兩位成員派工後各自的 uid 啟動 worker，工作後觀察到閒置退出")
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
