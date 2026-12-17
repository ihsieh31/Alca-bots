//go:build !linux || !alca_m7

package main

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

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

func loadServeConfig(path string) (Config, error) { return loadConfig(path) }
