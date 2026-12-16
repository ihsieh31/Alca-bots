package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/host"
)

// worker 模式只使用目前 process 的 uid 解析成員身分，不接受任意 client 指定 uid。
func runWorker(ctx context.Context, member string, cfg Config) error {
	short := strings.TrimPrefix(strings.TrimSpace(member), "alca-")
	if short == "" || strings.ContainsAny(short, "/\\") {
		return errors.New("-member 必須是已安裝的短名稱")
	}
	current, err := user.Current()
	if err != nil {
		return fmt.Errorf("查詢目前使用者: %w", err)
	}
	uid, err := strconv.ParseUint(current.Uid, 10, 32)
	if err != nil || uid == 0 {
		return errors.New("worker 必須由成員 uid 執行，不可由 root 執行")
	}
	unixName := current.Username
	if unixName != "alca-"+short {
		return fmt.Errorf("-member %q 與目前 OS 帳號 %q 不符", short, unixName)
	}
	home, err := host.MemberHome(cfg.DataDir, unixName)
	if err != nil {
		return err
	}
	return serveMemberWorker(ctx, cfg, host.WorkerIdentity{Name: unixName, Home: home, UID: uint32(uid)})
}

func serveMemberWorker(ctx context.Context, cfg Config, identity host.WorkerIdentity) error {
	short := strings.TrimPrefix(identity.Name, "alca-")
	socketDir, err := host.MemberWorkerSocketDir(cfg.DataDir, short)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(socketDir, 0o750); err != nil {
		return fmt.Errorf("建立 worker socket 目錄: %w", err)
	}
	socketPath := filepath.Join(socketDir, "worker.sock")
	if err := os.Remove(socketPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("移除舊 worker socket: %w", err)
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socketPath, Net: "unix"})
	if err != nil {
		return fmt.Errorf("監聽 worker socket: %w", err)
	}
	defer func() {
		_ = listener.Close()
		_ = os.Remove(socketPath)
	}()
	workspaceRoot := filepath.Join(identity.Home, "workspace")
	return host.ServeWorker(ctx, listener, identity, cfg.ServiceUID, cfg.ClaudeBin, workspaceRoot)
}
