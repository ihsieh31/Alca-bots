// Package vault 以 XChaCha20-Poly1305 加密保存機密，明文只短暫存在於記憶體。
package vault

import (
	"context"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
	"golang.org/x/crypto/chacha20poly1305"
)

const (
	dirPerm  = 0700
	filePerm = 0600
	saltSize = 32
)

var errSecretUsed = errors.New("secret 已清除")

// Ref 是機密的不透明識別碼。
type Ref string

// Secret 包住一次性解密的明文；Use 完成後仍可重複使用，Zero 後不可再用。
type Secret interface {
	Use(func([]byte) error) error
	Zero()
}

// KeySource 提供 XChaCha20-Poly1305 的 256-bit 主金鑰。
type KeySource interface {
	Key(context.Context) ([]byte, error)
}

// Vault 以一個檔案保存一筆機密；檔案名稱與 AAD 都綁定 kind 與 ref。
type Vault struct {
	dir  string
	keys KeySource
	salt [saltSize]byte
}

type secret struct {
	mu    sync.Mutex
	value []byte
}

// New 建立或開啟 vault 資料夾；呼叫者須確認 dir 的擁有者與權限。
func New(dir string, keys KeySource) (*Vault, error) {
	if dir == "" {
		return nil, errors.New("vault 目錄不可為空")
	}
	if keys == nil {
		return nil, errors.New("vault 金鑰來源不可為空")
	}
	if err := os.MkdirAll(dir, dirPerm); err != nil {
		return nil, fmt.Errorf("建立 vault 目錄: %w", err)
	}
	if err := os.Chmod(dir, dirPerm); err != nil {
		return nil, fmt.Errorf("設定 vault 目錄權限: %w", err)
	}
	created := &Vault{dir: dir, keys: keys}
	saltPath := filepath.Join(dir, ".salt")
	saltData, err := os.ReadFile(saltPath)
	if errors.Is(err, os.ErrNotExist) {
		if _, err := rand.Read(created.salt[:]); err != nil {
			return nil, fmt.Errorf("產生 vault salt: %w", err)
		}
		temp, err := os.CreateTemp(dir, ".vault-salt-*")
		if err != nil {
			return nil, fmt.Errorf("建立 salt 暫存檔: %w", err)
		}
		tempName := temp.Name()
		defer os.Remove(tempName)
		if err := temp.Chmod(filePerm); err != nil {
			temp.Close()
			return nil, fmt.Errorf("設定 salt 暫存檔權限: %w", err)
		}
		_, writeErr := temp.Write(created.salt[:])
		if writeErr == nil {
			writeErr = temp.Sync()
		}
		closeErr := temp.Close()
		if writeErr != nil {
			return nil, fmt.Errorf("寫入 vault salt: %w", writeErr)
		}
		if closeErr != nil {
			return nil, fmt.Errorf("關閉 vault salt 暫存檔: %w", closeErr)
		}
		if err := os.Rename(tempName, saltPath); err != nil {
			return nil, fmt.Errorf("提交 vault salt: %w", err)
		}
		syncDir(dir)
		return created, nil
	}
	if err != nil {
		return nil, fmt.Errorf("讀取 vault salt: %w", err)
	}
	if len(saltData) != saltSize {
		return nil, errors.New("vault salt 長度不正確")
	}
	copy(created.salt[:], saltData)
	return created, nil
}

// Put 加密 plaintext 並以不可猜測的 ref 保存；回傳前不保留明文。
func (v *Vault) Put(ctx context.Context, kind string, plaintext []byte) (Ref, error) {
	if kind == "" {
		return "", errors.New("機密種類不可為空")
	}
	id, err := protocol.NewID("vlt")
	if err != nil {
		return "", fmt.Errorf("產生機密識別碼: %w", err)
	}
	ref := Ref(id)
	aead, err := v.aead(ctx)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("產生 nonce: %w", err)
	}
	blob := aead.Seal(nil, nonce, plaintext, v.aad(kind, ref))
	defer clearBytes(blob)

	var payload []byte
	payload = append(payload, byte(len(kind)))
	payload = append(payload, kind...)
	payload = append(payload, nonce...)
	payload = append(payload, blob...)

	path := v.path(ref)
	temp, err := os.CreateTemp(v.dir, ".vault-*")
	if err != nil {
		return "", fmt.Errorf("建立暫存檔: %w", err)
	}
	tempName := temp.Name()
	defer os.Remove(tempName)
	if err := temp.Chmod(filePerm); err != nil {
		temp.Close()
		return "", fmt.Errorf("設定暫存檔權限: %w", err)
	}
	written, writeErr := temp.Write(payload)
	if writeErr == nil {
		writeErr = temp.Sync()
	}
	closeErr := temp.Close()
	if writeErr != nil {
		return "", fmt.Errorf("寫入暫存檔: %w", writeErr)
	}
	if closeErr != nil {
		return "", fmt.Errorf("關閉暫存檔: %w", closeErr)
	}
	if written != len(payload) {
		return "", errors.New("寫入暫存檔長度不符")
	}
	if err := os.Rename(tempName, path); err != nil {
		return "", fmt.Errorf("提交機密檔: %w", err)
	}
	syncDir(v.dir)
	return ref, nil
}

// Get 解密 ref 對應的機密；驗證失敗時不回傳任何 bytes。
func (v *Vault) Get(ctx context.Context, ref Ref) (Secret, error) {
	if !validRef(ref) {
		return nil, fmt.Errorf("取得 vault:%s: 無效識別碼", ref)
	}
	payload, err := os.ReadFile(v.path(ref))
	if err != nil {
		return nil, fmt.Errorf("取得 vault:%s: 讀取失敗", ref)
	}
	defer clearBytes(payload)
	if len(payload) < 1 {
		return nil, fmt.Errorf("取得 vault:%s: 內容損壞", ref)
	}
	kindLen := int(payload[0])
	if kindLen == 0 || len(payload) < 1+kindLen {
		return nil, fmt.Errorf("取得 vault:%s: 內容損壞", ref)
	}
	kind := string(payload[1 : 1+kindLen])
	rest := payload[1+kindLen:]
	aead, err := v.aead(ctx)
	if err != nil {
		return nil, fmt.Errorf("取得 vault:%s: 金鑰不可用", ref)
	}
	nonceSize := aead.NonceSize()
	if len(rest) < nonceSize+aead.Overhead() {
		return nil, fmt.Errorf("取得 vault:%s: 內容損壞", ref)
	}
	nonce, ciphertext := rest[:nonceSize], rest[nonceSize:]
	plaintext, err := aead.Open(nil, nonce, ciphertext, v.aad(kind, ref))
	if err != nil {
		clearBytes(plaintext)
		return nil, fmt.Errorf("取得 vault:%s: 驗證失敗", ref)
	}
	return &secret{value: plaintext}, nil
}

// Delete 移除 ref 對應的密文檔；不存在的 ref 視為已刪除。
func (v *Vault) Delete(ctx context.Context, ref Ref) error {
	if !validRef(ref) {
		return fmt.Errorf("刪除 vault:%s: 無效識別碼", ref)
	}
	err := os.Remove(v.path(ref))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("刪除 vault:%s: 移除失敗", ref)
	}
	if err == nil {
		syncDir(v.dir)
	}
	return nil
}

func (v *Vault) aead(ctx context.Context) (cipher.AEAD, error) {
	key, err := v.keys.Key(ctx)
	if err != nil {
		return nil, fmt.Errorf("讀取 vault 金鑰: %w", err)
	}
	defer clearBytes(key)
	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		return nil, fmt.Errorf("建立 vault 加密器: %w", err)
	}
	return aead, nil
}

func (v *Vault) path(ref Ref) string {
	return filepath.Join(v.dir, string(ref)+".bin")
}

func (v *Vault) aad(kind string, ref Ref) []byte {
	data := make([]byte, 0, len(kind)+len(ref)+2)
	kindLen := make([]byte, 2)
	binary.BigEndian.PutUint16(kindLen, uint16(len(kind)))
	data = append(data, kindLen...)
	data = append(data, kind...)
	data = append(data, ref...)
	digest := sha256.Sum256(v.salt[:])
	data = append(data, digest[:]...)
	return data
}

func validRef(ref Ref) bool {
	const prefix = "vlt_"
	const idLen = 32
	return len(ref) == len(prefix)+idLen && string(ref[:len(prefix)]) == prefix
}

func syncDir(dir string) {
	file, err := os.Open(dir)
	if err != nil {
		return
	}
	file.Sync()
	file.Close()
}

func clearBytes(value []byte) {
	for index := range value {
		value[index] = 0
	}
}

func (s *secret) Use(fn func([]byte) error) error {
	if fn == nil {
		return errors.New("機密使用回呼不可為空")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.value == nil {
		return errSecretUsed
	}
	return fn(s.value)
}

func (s *secret) Zero() {
	s.mu.Lock()
	defer s.mu.Unlock()
	clearBytes(s.value)
	s.value = nil
}
