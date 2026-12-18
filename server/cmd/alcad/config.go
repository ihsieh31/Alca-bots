// Package main 組裝 alcad 的 coordinator 與成員 worker。
package main

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// Config 是 coordinator 與 worker 共用的服務設定。
type Config struct {
	EnableActionApprovals bool
	Listen                string
	PublicOrigin          string
	DataDir               string
	HelperSocket          string
	ClaudeBin             string
	ServiceUID            uint32
	AdminGID              uint32
	GlobalLimit           int
	ShutdownSeconds       int
}

type configFile struct {
	EnableActionApprovals bool   `toml:"enable_action_approvals"`
	Listen                string `toml:"listen"`
	PublicOrigin          string `toml:"public_origin"`
	DataDir               string `toml:"data_dir"`
	HelperSocket          string `toml:"helper_socket"`
	ClaudeBin             string `toml:"claude_bin"`
	ServiceUID            uint64 `toml:"service_uid"`
	AdminGID              uint64 `toml:"admin_gid"`
	MaxConcurrentRuns     int    `toml:"max_concurrent_runs"`
	ShutdownSeconds       int    `toml:"shutdown_seconds"`
}

func loadConfig(path string) (Config, error) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return Config{}, errors.New("缺少設定檔路徑；請使用 -config <toml>")
	}
	content, err := os.ReadFile(trimmed)
	if err != nil {
		return Config{}, fmt.Errorf("讀取設定檔: %w", err)
	}
	var raw configFile
	if err := toml.Unmarshal(content, &raw); err != nil {
		return Config{}, fmt.Errorf("解析設定檔: %w", err)
	}
	return configFromFile(raw)
}

func configFromFile(raw configFile) (Config, error) {
	cfg := Config{
		EnableActionApprovals: raw.EnableActionApprovals,
		Listen:                strings.TrimSpace(raw.Listen),
		PublicOrigin:          strings.TrimRight(strings.TrimSpace(raw.PublicOrigin), "/"),
		DataDir:               strings.TrimSpace(raw.DataDir),
		HelperSocket:          strings.TrimSpace(raw.HelperSocket),
		ClaudeBin:             strings.TrimSpace(raw.ClaudeBin),
		GlobalLimit:           raw.MaxConcurrentRuns,
		ShutdownSeconds:       raw.ShutdownSeconds,
	}
	if raw.ServiceUID > uint64(^uint32(0)) || raw.AdminGID > uint64(^uint32(0)) {
		return Config{}, errors.New("service_uid 與 admin_gid 必須是 32 位元無號整數")
	}
	cfg.ServiceUID = uint32(raw.ServiceUID)
	cfg.AdminGID = uint32(raw.AdminGID)
	if cfg.Listen == "" {
		cfg.Listen = "127.0.0.1:7800"
	}
	if cfg.ClaudeBin == "" {
		cfg.ClaudeBin = "/usr/local/bin/claude"
	}
	if cfg.ShutdownSeconds <= 0 {
		cfg.ShutdownSeconds = 30
	}
	if err := validateConfig(cfg); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func validateConfig(cfg Config) error {
	if err := validateLoopback(cfg.Listen); err != nil && cfg.Listen != "127.0.0.1:0" && cfg.Listen != "[::1]:0" {
		return err
	}
	if err := validatePublicOrigin(cfg.PublicOrigin); err != nil {
		return err
	}
	if cfg.DataDir == "" || !filepath.IsAbs(cfg.DataDir) || filepath.Clean(cfg.DataDir) == string(filepath.Separator) {
		return errors.New("data_dir 必須是非根目錄的絕對路徑")
	}
	if cfg.HelperSocket == "" || !filepath.IsAbs(cfg.HelperSocket) {
		return errors.New("helper_socket 必須是絕對路徑")
	}
	if !filepath.IsAbs(cfg.ClaudeBin) {
		return errors.New("claude_bin 必須是絕對路徑")
	}
	if cfg.ServiceUID == 0 {
		return errors.New("service_uid 不可為 0；請填入 _alca 的 uid")
	}
	if cfg.GlobalLimit < 0 {
		return errors.New("max_concurrent_runs 不可為負數")
	}
	return nil
}

func validateLoopback(listen string) error {
	host, port, err := splitHostPort(listen)
	if err != nil {
		return fmt.Errorf("listen 必須是 127.0.0.1 或 ::1 的 host:port: %w", err)
	}
	switch host {
	case "127.0.0.1", "::1", "[::1]":
	default:
		return errors.New("listen 只允許 127.0.0.1 或 ::1；對外 HTTPS 由 Tailscale Serve 提供")
	}
	if port == "" {
		return errors.New("listen 缺少連接埠")
	}
	if number, err := strconv.Atoi(port); err != nil || number < 1 || number > 65535 {
		return errors.New("listen 的連接埠不合法")
	}
	return nil
}

func splitHostPort(value string) (string, string, error) {
	if strings.HasPrefix(value, "[") {
		end := strings.Index(value, "]")
		if end < 0 {
			return "", "", errors.New("IPv6 _host 缺少 ]")
		}
		host := value[:end+1]
		rest := value[end+1:]
		if !strings.HasPrefix(rest, ":") {
			return "", "", errors.New("缺少連接埠")
		}
		return host, strings.TrimPrefix(rest, ":"), nil
	}
	index := strings.LastIndex(value, ":")
	if index < 0 {
		return "", "", errors.New("缺少 host:port")
	}
	return value[:index], value[index+1:], nil
}

func validatePublicOrigin(origin string) error {
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil ||
		parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Path != "" {
		return errors.New("public_origin 必須是不含路徑與查詢的 HTTPS URL")
	}
	return nil
}
