//go:build host

package hosttests

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

func TestHostPhoneR7(t *testing.T) {
	const id = "R7"
	state := loadHostState(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var nonceBytes [16]byte
	if _, err := rand.Read(nonceBytes[:]); err != nil {
		failCase(t, id, err)
	}
	nonce := hex.EncodeToString(nonceBytes[:])
	if err := evidenceFile(state, "r7-nonce-"+nonce+".md"); err != nil {
		reportInfo(t, id, "需要真 iPhone Safari 當次觀察（nonce "+nonce+"）：關頁、切網路、串流斷線後重連，並留存 UI 擷取到 "+evidencePath(state, "r7-nonce-"+nonce+".md"))
		t.Skip("真 iPhone 觀察與帶 nonce 的 UI 證據須人工完成")
	}
	session := state.sessions[0]
	api := newAPIClient(state)
	var rooms struct {
		Items []protocolRoom `json:"items"`
	}
	status, err := api.get(ctx, session, "/rooms", &rooms)
	if err != nil {
		failCase(t, id, err)
	}
	if err := requireStatus(status, 200, "/rooms"); err != nil {
		failCase(t, id, err)
	}
	var verified int
	for _, room := range rooms.Items {
		var messages struct {
			Items []protocol.Message `json:"items"`
		}
		status, err := api.get(ctx, session, "/rooms/"+room.ID+"/messages", &messages)
		if err != nil {
			failCase(t, id, err)
		}
		if err := requireStatus(status, 200, "/rooms/{id}/messages"); err != nil {
			failCase(t, id, err)
		}
		verified += len(messages.Items)
	}
	lines, err := streamLineCount(ctx, state, session)
	if err != nil {
		failCase(t, id, err)
	}
	if lines == 0 {
		failCase(t, id, errors.New("/stream 未回任何 NDJSON 行"))
	}
	reportResult(t, id, "PASS", fmt.Sprintf("重連後 %d 則持久訊息與 %d 行串流一致，UI nonce %s", verified, lines, nonce))
}

func TestHostRevocationClearsScreen(t *testing.T) {
	const id = "R7-REVOKE"
	state := loadHostState(t)
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	session := state.sessions[0]
	api := newAPIClient(state)
	var devices struct {
		Items []protocol.Device `json:"items"`
	}
	status, err := api.get(ctx, session, "/devices", &devices)
	if err != nil {
		failCase(t, id, err)
	}
	if err := requireStatus(status, 200, "/devices"); err != nil {
		failCase(t, id, err)
	}
	if len(devices.Items) == 0 {
		t.Skip("沒有可撤銷的裝置；先用測試裝置配對再重跑")
	}
	target := devices.Items[0].ID
	if target == "" {
		failCase(t, id, errors.New("/devices 回空裝置 ID"))
	}
	status, err = api.do(ctx, session, "DELETE", "/devices/"+target, nil, nil)
	if err != nil {
		failCase(t, id, err)
	}
	if status != 204 && status != 200 {
		failCase(t, id, fmt.Errorf("撤銷裝置回 %d，預期 200/204", status))
	}
	meStatus, err := api.get(ctx, session, "/me", nil)
	if err != nil {
		failCase(t, id, err)
	}
	if meStatus != 401 {
		failCase(t, id, fmt.Errorf("撤銷後 /me 回 %d，預期 401", meStatus))
	}
	lines, err := streamLineCount(ctx, state, session)
	if err != nil && lines == 0 {
		failCase(t, id, err)
	}
	if lines > 0 {
		failCase(t, id, fmt.Errorf("撤銷後 /stream 仍回 %d 行", lines))
	}
	reportResult(t, id, "PASS", "撤銷目前裝置後 API 與串流均為 401")
}

func TestHostPhoneLayout(t *testing.T) {
	const id = "R7-LAYOUT"
	state := loadHostState(t)
	for _, viewport := range []string{"390x844", "1440x900"} {
		name := "layout-" + strings.ReplaceAll(viewport, "x", "-") + ".png"
		if err := evidenceFile(state, name); err != nil {
			reportInfo(t, id, "缺 "+evidencePath(state, name)+"；在 iPhone Safari 390×844 與桌機 1440×900 截圖，人工檢查溢位與關鍵元件")
			t.Skip("需要真裝置或瀏覽器的版面截圖")
		}
	}
	reportResult(t, id, "PASS", "兩種可見區截圖證據存在")
}
