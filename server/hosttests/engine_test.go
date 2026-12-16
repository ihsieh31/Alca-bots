//go:build host

package hosttests

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

func TestHostClaudeReadCancelResume(t *testing.T) {
	const id = "R3"
	state := loadHostState(t)
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	pin := readVersion(t)
	if pin.Version == "" || pin.SHA256 == "" {
		failCase(t, id, errors.New("version.json 缺 Claude Code 版本或 sha256"))
	}
	if err := evidenceFile(state, "claude-version.txt"); err != nil {
		reportInfo(t, id, "缺真 Claude 執行版本與 SHA 證據；執行 `claude --version` 與二進位 sha256 後寫入 "+evidencePath(state, "claude-version.txt"))
		t.Skip("真引擎版本未驗證")
	}
	raw, err := os.ReadFile(evidencePath(state, "claude-version.txt"))
	if err != nil {
		failCase(t, id, err)
	}
	report := string(raw)
	if !strings.Contains(report, pin.Version) || !strings.Contains(report, pin.SHA256) {
		failCase(t, id, fmt.Errorf("真執行版本/SHA 與 version.json 不符（%s/%s）", pin.Version, pin.SHA256))
	}
	api := newAPIClient(state)
	session := state.sessions[0]
	clientID := "hosttests-engine-" + fmt.Sprint(time.Now().UnixNano())
	var room protocolRoom
	status, err := api.post(ctx, session, "/rooms", map[string]any{"client_id": clientID + "-room", "title": "engine"}, &room)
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
	status, err = api.post(ctx, session, "/rooms/"+room.ID+"/messages", map[string]any{
		"client_id": clientID + "-msg",
		"text":      "只讀取目前工作區，列出可見檔案後停止",
	}, &message)
	if err != nil {
		failCase(t, id, err)
	}
	if err := requireStatus(status, 201, "/rooms/{id}/messages"); err != nil {
		failCase(t, id, err)
	}
	var runs struct {
		Items []protocol.Run `json:"items"`
	}
	status, err = api.get(ctx, session, "/runs?room_id="+room.ID, &runs)
	if err != nil {
		failCase(t, id, err)
	}
	if err := requireStatus(status, 200, "/runs"); err != nil {
		failCase(t, id, err)
	}
	if len(runs.Items) == 0 {
		failCase(t, id, errors.New("送訊息後沒有 run"))
	}
	run := runs.Items[0]
	status, err = api.post(ctx, session, "/runs/"+run.ID+"/cancel", nil, &run)
	if err != nil {
		failCase(t, id, err)
	}
	if err := requireStatus(status, 200, "/runs/{id}/cancel"); err != nil {
		failCase(t, id, err)
	}
	resume := protocol.ResumeIntent{ClientID: clientID + "-resume", ExpectedAttemptID: run.CurrentAttemptID}
	status, err = api.post(ctx, session, "/runs/"+run.ID+"/resume", resume, &run)
	if err != nil {
		failCase(t, id, err)
	}
	if status != 200 && status != 409 {
		failCase(t, id, fmt.Errorf("續跑回 %d，預期 200 或 409 resume_confirmation_required", status))
	}
	for _, name := range []string{"claude-read.json", "claude-cancel.json", "claude-resume.json"} {
		if err := evidenceFile(state, name); err != nil {
			failCase(t, id, err)
		}
	}
	reportResult(t, id, "PASS", "真引擎版本固定，唯讀、取消與人確認續跑證據齊全")
}

func TestHostClaudeContractRecording(t *testing.T) {
	const id = "R3-RECORDING"
	state := loadHostState(t)
	manifest := evidencePath(state, "claude-contract-manifest.json")
	raw, err := os.ReadFile(manifest)
	if err != nil {
		reportInfo(t, id, "缺合成資料與真回合錄製清單；用真 Claude 產生唯讀/拒絕/程序組收完的清理前錄製，再寫入 "+manifest)
		t.Skip("真契約錄製須在主機產生")
	}
	pin := readVersion(t)
	document := string(raw)
	if !strings.Contains(document, pin.Version) || !strings.Contains(document, pin.SHA256) {
		failCase(t, id, errors.New("錄製清單的 Claude 版本/SHA 與 version.json 不符"))
	}
	for _, name := range []string{"read-only.json", "cross-dir-denied.json", "process-group-reaped.json"} {
		if err := evidenceFile(state, filepath.Join("claude-contract", name)); err != nil {
			failCase(t, id, err)
		}
	}
	reportResult(t, id, "PASS", "錄製清單與三類真契約證據存在")
}

func TestHostAdminMemberManagement(t *testing.T) {
	const id = "A1"
	state := loadHostState(t)
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	api := newAPIClient(state)
	var users struct {
		Items []protocol.User `json:"items"`
	}
	status, err := api.get(ctx, state.sessions[0], "/admin/users", &users)
	if err != nil {
		failCase(t, id, err)
	}
	if err := requireStatus(status, 200, "/admin/users"); err != nil {
		failCase(t, id, err)
	}
	for _, user := range users.Items {
		if user.Role != "owner" && user.Role != "admin" && user.Role != "member" {
			failCase(t, id, fmt.Errorf("使用者 %s 的角色 %q 不在 M1 契約內", user.ID, user.Role))
		}
	}
	var invite protocol.Invite
	status, err = api.post(ctx, state.sessions[0], "/admin/users/"+users.Items[0].ID+"/invite", nil, &invite)
	if err != nil {
		failCase(t, id, err)
	}
	if status != 200 && status != 201 {
		failCase(t, id, fmt.Errorf("產生開通碼回 %d，預期 200/201", status))
	}
	if invite.Code == "" {
		failCase(t, id, errors.New("開通碼為空"))
	}
	reportResult(t, id, "PASS", "成員列舉與開通碼符合 protocol 契約")
}

func TestHostHumanFileHandoff(t *testing.T) {
	const id = "P1"
	state := loadHostState(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	api := newAPIClient(state)
	requester, owner := state.sessions[0], state.sessions[1]
	spec := map[string]any{
		"client_id":     "hosttests-request-" + fmt.Sprint(time.Now().UnixNano()),
		"owner_user_id": sessionKey(owner),
		"description":   "hosttests 人請人批",
		"reason":        "驗證一次性交付",
		"source_run_id": "hosttests-source-run",
		"paths":         []string{"workspace/report.txt"},
	}
	var request protocol.AccessRequest
	status, err := api.post(ctx, requester, "/access-requests", spec, &request)
	if err != nil {
		failCase(t, id, err)
	}
	if status != 200 && status != 201 {
		failCase(t, id, fmt.Errorf("建立存取請求回 %d", status))
	}
	if request.ID == "" {
		failCase(t, id, errors.New("存取請求沒有 ID"))
	}
	var ownerView struct {
		Items []map[string]any `json:"items"`
	}
	status, err = api.get(ctx, owner, "/access-requests", &ownerView)
	if err != nil {
		failCase(t, id, err)
	}
	if err := requireStatus(status, 200, "/access-requests"); err != nil {
		failCase(t, id, err)
	}
	for _, item := range ownerView.Items {
		if _, ok := item["source_run_id"]; ok {
			failCase(t, id, errors.New("owner 投影不應含 source_run_id"))
		}
	}
	if err := evidenceFile(state, "p1-delivery.json"); err != nil {
		reportInfo(t, id, "核准、交付與下載收據須人工按請求 "+request.ID+" 完成；結果寫入 "+evidencePath(state, "p1-delivery.json"))
		t.Skip("人請人批人下載需要真交付證據")
	}
	reportResult(t, id, "PASS", "請求可見性與交付收據符合契約")
}

func TestHostOriginReachable(t *testing.T) {
	const id = "H0-ORIGIN"
	state := loadHostState(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(state.cfg.Origin, "/")+"/me", nil)
	if err != nil {
		failCase(t, id, err)
	}
	req.Header.Set("Cookie", "alca_session="+state.sessions[0].Token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		failCase(t, id, err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
	if resp.StatusCode != 200 {
		failCase(t, id, fmt.Errorf("gateway /me 回 %d", resp.StatusCode))
	}
	reportResult(t, id, "PASS", "真 HTTPS gateway 可達")
}
