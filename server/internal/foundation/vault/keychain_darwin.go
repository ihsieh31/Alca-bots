package vault

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

type keychain struct {
	service string
	account string
}

// NewKeychain 回到達一次 Keychain 讀取主金鑰；金鑰需由安裝程序先寫入。
func NewKeychain(service, account string) KeySource {
	return &keychain{service: service, account: account}
}

func (source *keychain) Key(ctx context.Context) ([]byte, error) {
	if source.service == "" || source.account == "" {
		return nil, errors.New("Keychain 服務或帳號未設定，需由安裝程序寫入主金鑰")
	}
	cmd := exec.CommandContext(ctx, "security", "find-generic-password", "-w", "-s", source.service, "-a", source.account)
	output, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("讀取 Keychain 主金鑰失敗：請先由安裝程序寫入 %s/%s", source.service, source.account)
	}
	key := make([]byte, 0, len(output))
	for _, line := range strings.Split(string(output), "\n") {
		key = append(key, line...)
	}
	if len(key) != chachaKeySize {
		clearBytes(key)
		return nil, errors.New("Keychain 主金鑰長度不正確，需由安裝程序重新寫入")
	}
	return key, nil
}

const chachaKeySize = 32
