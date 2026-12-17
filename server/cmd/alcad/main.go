package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/ihsieh31/alca-bots/server/internal/edge/gateway/static"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/host"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/vault"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "alcad:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New("用法: alcad serve|worker|control|health")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	switch args[0] {
	case "serve":
		flags := flag.NewFlagSet("serve", flag.ContinueOnError)
		configPath := flags.String("config", "", "coordinator 設定檔路徑")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		return runServe(ctx, *configPath)
	case "worker":
		flags := flag.NewFlagSet("worker", flag.ContinueOnError)
		member := flags.String("member", "", "已安裝的成員短名稱")
		configPath := flags.String("config", "", "coordinator 設定檔路徑")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		cfg, err := loadConfig(*configPath)
		if err != nil {
			return err
		}
		return runWorker(ctx, *member, cfg)
	case "control":
		flags := flag.NewFlagSet("control", flag.ContinueOnError)
		socket := flags.String("socket", "", "control socket 路徑")
		method := flags.String("method", "", "control 方法")
		params := flags.String("params", "", "JSON 參數")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		return runControl(ctx, *socket, *method, *params, os.Stdout)
	case "health":
		flags := flag.NewFlagSet("health", flag.ContinueOnError)
		configPath := flags.String("config", "", "coordinator 設定檔路徑")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		return runHealth(*configPath, os.Stdout)
	default:
		return fmt.Errorf("未知指令 %q", args[0])
	}
}

func runServe(ctx context.Context, configPath string) error {
	cfg, err := loadServeConfig(configPath)
	if err != nil {
		return err
	}
	if _, err := static.Index(); err != nil {
		return fmt.Errorf("release build 缺少嵌入的 Web index.html；請先 npm build 再執行 embed-web.sh: %w", err)
	}
	staticRoot, err := static.Root()
	if err != nil {
		return fmt.Errorf("讀取嵌入網頁: %w", err)
	}
	accounts := host.NewAccounts(cfg.HelperSocket)
	workers, logins := host.NewWorkers(accounts, cfg.ServiceUID, "m1")
	deps := Dependencies{
		Accounts: accounts,
		Workers:  workers,
		Logins:   logins,
		Keys:     vault.NewKeychain("dev.alca.alcad", "master"),
		FS:       host.NewFS(),
		Static:   staticRoot,
	}
	app, err := Assemble(ctx, cfg, deps)
	if err != nil {
		return err
	}
	if err := app.Start(ctx); err != nil {
		_ = app.Close(ctx)
		return err
	}
	<-ctx.Done()
	return app.Close(context.Background())
}
