//go:build host

package hosttests

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

func TestHostH1ProvisionRecovery(t *testing.T) {
	const id = "H1"
	state := loadHostState(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := checkControlReachable(ctx, state); err != nil {
		failCase(t, id, err)
	}
	if !state.cfg.TestProvision {
		reportInfo(t, id, "合成成員佈建需先授權：設 "+envTestProvision+"=1；否則不自動建測試帳號或碰真帳號")
		t.Skip("未授權建立合成成員")
	}
	var before struct {
		Items []protocol.User `json:"items"`
	}
	api := newAPIClient(state)
	status, err := api.get(ctx, state.sessions[0], "/admin/users", &before)
	if err != nil {
		failCase(t, id, err)
	}
	if err := requireStatus(status, 200, "/admin/users"); err != nil {
		failCase(t, id, err)
	}
	name := fmt.Sprintf("probe%02d", time.Now().UnixNano()%1000)
	spec := protocol.UserSpec{ClientID: "hosttests-" + name, Name: name, DisplayName: "Host test " + name, Role: "member"}
	var created protocol.User
	status, err = api.post(ctx, state.sessions[0], "/admin/users", spec, &created)
	if err != nil {
		failCase(t, id, err)
	}
	if err := requireStatus(status, 201, "/admin/users"); err != nil {
		failCase(t, id, err)
	}
	var repeated protocol.User
	status, err = api.post(ctx, state.sessions[0], "/admin/users", spec, &repeated)
	if err != nil {
		failCase(t, id, err)
	}
	if status != 201 && status != 200 {
		failCase(t, id, fmt.Errorf("重送建立成員回 %d，預期同一筆 200/201", status))
	}
	if repeated.ID != created.ID {
		failCase(t, id, fmt.Errorf("重送建立成員回不同 ID：%s 與 %s", created.ID, repeated.ID))
	}
	if created.UnixUID == 0 || created.UnixUser == "" {
		failCase(t, id, errors.New("新增成員未回完整的 OS 帳號資訊"))
	}
	var after struct {
		Items []protocol.User `json:"items"`
	}
	status, err = api.get(ctx, state.sessions[0], "/admin/users", &after)
	if err != nil {
		failCase(t, id, err)
	}
	if err := requireStatus(status, 200, "/admin/users"); err != nil {
		failCase(t, id, err)
	}
	if len(after.Items) != len(before.Items)+1 {
		failCase(t, id, fmt.Errorf("新增前 %d 位、新增後 %d 位成員", len(before.Items), len(after.Items)))
	}
	for _, user := range after.Items {
		if user.ID == created.ID {
			if err := checkProtocolUser(user, sessionRecord{User: created.UnixUser, UID: created.UnixUID}); err != nil {
				failCase(t, id, err)
			}
		}
	}
	if err := evidenceFile(state, "h1-provision.json"); err != nil {
		failCase(t, id, err)
	}
	reportResult(t, id, "PASS", "helper 佈建、重新列舉與私有證據一致")
}

func TestHostH3Disable(t *testing.T) {
	const id = "H3"
	state := loadHostState(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	api := newAPIClient(state)
	target := state.sessions[1]
	key := sessionKey(target)
	var me protocol.User
	status, err := api.get(ctx, target, "/me", &struct {
		User *protocol.User `json:"user"`
	}{User: &me})
	if err != nil {
		failCase(t, id, err)
	}
	if err := requireStatus(status, 200, "/me"); err != nil {
		failCase(t, id, err)
	}
	if me.ID == "" {
		failCase(t, id, errors.New("/me 未回使用者 ID"))
	}
	status, err = api.do(ctx, state.sessions[0], "PATCH", "/admin/users/"+me.ID, []byte(`{"state":"disabled"}`), nil)
	if err != nil {
		failCase(t, id, err)
	}
	if err := requireStatus(status, 200, "/admin/users/{id}"); err != nil {
		failCase(t, id, err)
	}
	meStatus, err := api.get(ctx, target, "/me", nil)
	if err != nil {
		failCase(t, id, err)
	}
	if meStatus != 401 {
		failCase(t, id, fmt.Errorf("停用後 /me 回 %d，預期 401", meStatus))
	}
	streamCount, err := streamLineCount(ctx, state, target)
	if err != nil && streamCount == 0 {
		failCase(t, id, err)
	}
	if streamCount > 0 {
		failCase(t, id, fmt.Errorf("停用後 /stream 仍回 %d 行", streamCount))
	}
	var workers struct {
		Version string `json:"version"`
	}
	client := newControlClient(state.cfg.ControlSocket)
	if err := client.call(ctx, "health", nil, &workers); err != nil {
		failCase(t, id, err)
	}
	if err := evidenceFile(state, "h3-disable.json"); err != nil {
		failCase(t, id, err)
	}
	reportResult(t, id, "PASS", "停用後 session 與串流拒絕，私有證據存在（帳號 "+key+"）")
}
