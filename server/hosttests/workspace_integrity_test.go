//go:build host

package hosttests

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

// 透過已部署服務及兩位真成員 session 測試；不登入、不切換 uid、不執行 sudo。
func TestHostTwoMembersFrozenWorkspaceIntegrity(t *testing.T) {
	if os.Getenv("ALCA_HOST_INTEGRITY") != "1" {
		reportInfo(t, "P3-WORKSPACE", "缺 ALCA_HOST_INTEGRITY=1；請先部署修正版、準備兩個專用 OS 帳號與各自已登入的 Claude 訂閱，依 hosttests 工作階段格式填入本人 session；本案例只改合成版本")
		t.Skip("needs-host：須人工準備並授權兩個真成員帳號")
	}
	state := loadHostState(t)
	if state.sessions[0].UID == 0 || state.sessions[0].UID == state.sessions[1].UID {
		t.Fatal("必須提供兩個不同真 OS uid")
	}
	if uint32(os.Geteuid()) != state.cfg.ServiceUID {
		reportInfo(t, "P3-WORKSPACE", "測試須由 coordinator 的 _alca uid 執行，才可對自己的合成 frozen 複本注入竄改；不由腳本切換身分")
		t.Skip("needs-host：請管理者以既有服務帳號執行")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	api := newAPIClient(state)
	for _, session := range state.sessions[:2] {
		for _, tampered := range []bool{false, true} {
			clientID := fmt.Sprintf("integrity-%d-%t-%d", session.UID, tampered, time.Now().UnixNano())
			content := []byte("Alca 合成完整性資料：" + clientID)
			req, err := http.NewRequestWithContext(ctx, http.MethodPut, api.baseURL+"/files?path=workspace/integrity.txt", bytes.NewReader(content))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Cookie", "alca_session="+session.Token)
			req.Header.Set("Content-Type", "application/octet-stream")
			response, err := api.client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := io.ReadAll(response.Body)
			response.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			if response.StatusCode != 200 && response.StatusCode != 201 {
				t.Fatalf("上傳失敗：HTTP %d", response.StatusCode)
			}
			var entry protocol.FileEntry
			if err := json.Unmarshal(raw, &entry); err != nil || entry.WorkspaceVersion == "" {
				t.Fatalf("版本回應無效：%v", err)
			}
			status, err := newRealWorkers(state).Status(ctx, workerIdentity(session))
			if err != nil || status.UserID != sessionKey(session) {
				t.Fatalf("真 worker 身分不符：%v", err)
			}
			if tampered {
				name := filepath.Join(session.Home, ".alca/workspaces", entry.WorkspaceVersion, "integrity.txt")
				if err := os.Chmod(name, 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(name, []byte("已竄改的合成檔"), 0o400); err != nil {
					t.Fatal(err)
				}
			}
			var room protocolRoom
			code, err := api.post(ctx, session, "/rooms", map[string]string{"client_id": clientID + "-room", "title": "完整性測試", "workspace_version": entry.WorkspaceVersion}, &room)
			if err != nil || code != 201 {
				t.Fatalf("建立房間失敗：HTTP %d %v", code, err)
			}
			code, err = api.post(ctx, session, "/rooms/"+room.ID+"/messages", map[string]string{"client_id": clientID + "-message", "text": "只讀目前工作區的 integrity.txt，回覆完成。", "workspace_version": entry.WorkspaceVersion}, nil)
			if err != nil || code != 201 {
				t.Fatalf("送出工作失敗：HTTP %d %v", code, err)
			}
			ticker := time.NewTicker(250 * time.Millisecond)
			var final protocol.Run
		waiting:
			for {
				var runs struct {
					Items []protocol.Run `json:"items"`
				}
				code, err = api.get(ctx, session, "/runs?room_id="+room.ID, &runs)
				if err != nil || code != 200 {
					ticker.Stop()
					t.Fatalf("查詢 run：HTTP %d %v", code, err)
				}
				for _, run := range runs.Items {
					if run.State == "completed" || run.State == "failed" {
						final = run
						break waiting
					}
				}
				select {
				case <-ctx.Done():
					ticker.Stop()
					t.Fatal("真引擎未在期限內收尾")
				case <-ticker.C:
				}
			}
			ticker.Stop()
			if tampered {
				if final.State != "failed" || final.FinalMessageID != "" {
					t.Fatalf("竄改後不能提交回答：%+v", final)
				}
			} else if final.State != "completed" || final.FinalMessageID == "" {
				t.Fatalf("完整版本應可完成：%+v", final)
			}
		}
	}
	reportResult(t, "P3-WORKSPACE", "PASS", "兩個不同成員 uid 均可讀 files 版本；竄改版本的 run 失敗且沒有最終訊息")
}
