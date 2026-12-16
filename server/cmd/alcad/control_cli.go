package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/ihsieh31/alca-bots/server/internal/edge/control"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

// runControl 處理 alcad control 指令。invite code 只寫入互動終端。
func runControl(ctx context.Context, socket, method, params string, stdout io.Writer) error {
	socket = strings.TrimSpace(socket)
	method = strings.TrimSpace(method)
	params = strings.TrimSpace(params)
	if socket == "" || method == "" {
		return errors.New("-socket 與 -method 不可為空")
	}
	var raw json.RawMessage
	if params != "" {
		if !json.Valid([]byte(params)) {
			return errors.New("-params 必須是合法的 JSON 物件")
		}
		raw = json.RawMessage(params)
	}
	result, err := control.Call(ctx, socket, method, raw)
	if err != nil {
		return fmt.Errorf("control 呼叫 %s: %w", method, err)
	}
	if method != "bootstrap.create_owner" {
		_, err = fmt.Fprintln(stdout, string(result))
		return err
	}
	var created struct {
		UserID     string `json:"user_id"`
		InviteCode string `json:"invite_code"`
		ExpiresAt  string `json:"expires_at"`
	}
	if err := json.Unmarshal(result, &created); err != nil {
		return fmt.Errorf("解析 bootstrap.create_owner 結果: %w", err)
	}
	if _, err := fmt.Fprintf(stdout, "{\"user_id\":%q}\n", created.UserID); err != nil {
		return err
	}
	if interactiveTerminal(stdout) {
		_, err = fmt.Fprintf(stdout, "配對碼：%s（%s 前有效，請勿貼入 log）\n", created.InviteCode, created.ExpiresAt)
		return err
	}
	_ = created.InviteCode
	_, err = fmt.Fprintln(stdout, "INFO 配對碼已產生；請在互動終端重新執行 control bootstrap.create_owner 讀取。")
	return err
}

func interactiveTerminal(writer io.Writer) bool {
	file, ok := writer.(*os.File)
	if !ok {
		return false
	}
	info, err := file.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}

// runHealth 在沒有部署時明確說明缺少的前置條件，不回報健康。
func runHealth(configPath string, stdout io.Writer) error {
	cfg, err := loadConfig(configPath)
	if err != nil {
		fmt.Fprintf(stdout, "INFO 尚無可用的 alcad 部署：%v\n", err)
		fmt.Fprintln(stdout, "INFO 需要 alca.toml、root helper socket、成員 worker 與 Tailscale Serve 後才能檢查健康。")
		return nil
	}
	result, err := control.Call(context.Background(), filepath.Join(cfg.DataDir, "run", "control.sock"), "health", nil)
	if err != nil {
		fmt.Fprintf(stdout, "INFO 尚無法連線 alcad control：%v\n", err)
		fmt.Fprintln(stdout, "INFO 需要 _alca root helper、已安裝的成員 worker 與 Tailscale Serve 後才能檢查健康。")
		return nil
	}
	var health protocol.Health
	if err := json.Unmarshal(result, &health); err != nil {
		return fmt.Errorf("解析 health 結果: %w", err)
	}
	_, err = fmt.Fprintf(stdout, "state=%s helper=%s engine=%s tailnet=%s sessiond=%s\n",
		health.State, health.Helper, health.Engine, health.Tailnet, health.Sessiond)
	return err
}
