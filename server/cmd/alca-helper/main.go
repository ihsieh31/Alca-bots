// alca-helper 是唯一的 root 常駐程序：只做帳號、ACL 與成員 worker 的啟停。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/host"
)

const (
	defaultHelperSocket = "/var/run/alca/helper.sock"
	defaultDataRoot     = "/Users/Shared/AlcaData"
	serviceAccountName  = "_alca"
)

type config struct {
	socket     string
	root       string
	serviceUID uint32
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil)).With("module", "alca-helper")
	if err := run(logger); err != nil {
		logger.Error("alca-helper 結束", "code", "helper_failed")
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	var cfg config
	var serviceUID uint64
	flag.StringVar(&cfg.socket, "socket", defaultHelperSocket, "helper unix socket 路徑")
	flag.StringVar(&cfg.root, "root", defaultDataRoot, "ALCA_DATA 根目錄")
	flag.Uint64Var(&serviceUID, "service-uid", 0, "_alca 的 uid；0 表示自動查詢")
	flag.Parse()

	if os.Geteuid() != 0 {
		return errors.New("alca-helper 必須以 root 執行")
	}
	if cfg.socket == "" || cfg.root == "" {
		return errors.New("socket 與資料根目錄不可為空")
	}
	if serviceUID > uint64(^uint32(0)) {
		return errors.New("service-uid 超出範圍")
	}

	uid := uint32(serviceUID)
	if uid == 0 {
		looked, err := lookupAccountUID(serviceAccountName)
		if err != nil {
			return fmt.Errorf("查詢 %s uid: %w", serviceAccountName, err)
		}
		if looked == 0 {
			return fmt.Errorf("%s 的 uid 不可為 0", serviceAccountName)
		}
		uid = looked
	}
	gid, err := lookupGroupGID(serviceAccountName)
	if err != nil {
		return fmt.Errorf("查詢 %s gid: %w", serviceAccountName, err)
	}

	listener, err := listenHelperSocket(cfg.socket, gid)
	if err != nil {
		return err
	}
	defer func() {
		_ = listener.Close()
		_ = os.Remove(cfg.socket)
	}()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	logger.Info("alca-helper 啟動", "code", "started")
	if err := host.ServeHelper(ctx, listener, uid, cfg.root); err != nil {
		return fmt.Errorf("helper 服務: %w", err)
	}
	logger.Info("alca-helper 停止", "code", "shutdown")
	return nil
}

func listenHelperSocket(socket string, gid uint32) (*net.UnixListener, error) {
	dir := filepath.Dir(socket)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("建立 socket 目錄: %w", err)
	}
	if info, err := os.Lstat(socket); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("socket 路徑已存在且不是 socket: %s", socket)
		}
		if err := os.Remove(socket); err != nil {
			return nil, fmt.Errorf("移除舊 socket: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("檢查 socket 路徑: %w", err)
	}

	// 先以嚴格 umask 建立 socket，再調整權限，避免建立到 chmod 之間短暫過寬。
	oldMask := syscall.Umask(0o177)
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	syscall.Umask(oldMask)
	if err != nil {
		return nil, fmt.Errorf("建立 helper socket: %w", err)
	}
	if err := os.Chmod(socket, 0o660); err != nil {
		_ = listener.Close()
		_ = os.Remove(socket)
		return nil, fmt.Errorf("設定 socket 權限: %w", err)
	}
	if err := os.Chown(socket, 0, int(gid)); err != nil {
		_ = listener.Close()
		_ = os.Remove(socket)
		return nil, fmt.Errorf("設定 socket 群組: %w", err)
	}
	return listener, nil
}

func lookupAccountUID(account string) (uint32, error) {
	record, err := user.Lookup(account)
	if err != nil {
		return 0, err
	}
	parsed, err := strconv.ParseUint(record.Uid, 10, 32)
	if err != nil {
		return 0, fmt.Errorf("解析 uid 輸出: %w", err)
	}
	return uint32(parsed), nil
}

func lookupGroupGID(group string) (uint32, error) {
	record, err := user.LookupGroup(group)
	if err != nil {
		return 0, err
	}
	parsed, err := strconv.ParseUint(record.Gid, 10, 32)
	if err != nil {
		return 0, fmt.Errorf("解析 gid 輸出: %w", err)
	}
	return uint32(parsed), nil
}
