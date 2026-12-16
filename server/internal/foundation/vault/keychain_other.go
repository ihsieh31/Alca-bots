//go:build !darwin

package vault

import (
	"context"
	"errors"
)

// NewKeychain 在非 macOS 平台保留相同型的建構子；實際主金鑰需由安裝程序提供檔案。
func NewKeychain(service, account string) KeySource {
	return unavailableKeySource{}
}

type unavailableKeySource struct{}

func (unavailableKeySource) Key(context.Context) ([]byte, error) {
	return nil, errors.New("此平台不支援系統 Keychain，主金鑰需由安裝程序提供")
}
