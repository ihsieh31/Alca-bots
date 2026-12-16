package vault_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/vault"
)

type testKeySource struct {
	key []byte
}

func (source testKeySource) Key(context.Context) ([]byte, error) {
	key := append([]byte(nil), source.key...)
	return key, nil
}

func newTestKey(t *testing.T) testKeySource {
	t.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatalf("產生測試金鑰: %v", err)
	}
	return testKeySource{key: key}
}

func newTestVault(t *testing.T, keys vault.KeySource) (string, *vault.Vault) {
	t.Helper()
	storeDir := filepath.Join(t.TempDir(), "vault")
	created, err := vault.New(storeDir, keys)
	if err != nil {
		t.Fatalf("建立 vault: %v", err)
	}
	return storeDir, created
}

func refPath(dir string, ref vault.Ref) string {
	return filepath.Join(dir, string(ref)+".bin")
}

func TestVaultRoundTripAndZero(t *testing.T) {
	dir, created := newTestVault(t, newTestKey(t))
	ctx := context.Background()
	plaintext := []byte("claude-oauth-token-請勿外洩")
	ref, err := created.Put(ctx, "subscription", plaintext)
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	if !strings.HasPrefix(string(ref), "vlt_") {
		t.Fatalf("ref 前綴 = %q，期望 vlt_", ref)
	}

	secret, err := created.Get(ctx, ref)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	var seen []byte
	if err := secret.Use(func(value []byte) error {
		seen = append([]byte(nil), value...)
		return nil
	}); err != nil {
		t.Fatalf("Use: %v", err)
	}
	if !bytes.Equal(seen, plaintext) {
		t.Fatalf("明文 = %q，期望 %q", seen, plaintext)
	}

	secret.Zero()
	if err := secret.Use(func([]byte) error {
		return errors.New("不應在 Zero 後使用")
	}); err == nil {
		t.Fatal("Zero 後 Use 應失敗")
	}

	info, err := os.Stat(refPath(dir, ref))
	if err != nil {
		t.Fatalf("查詢密文檔: %v", err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("密文檔權限 = %o，期望 600", info.Mode().Perm())
	}
}

func TestCopiedDirectoryCannotDecrypt(t *testing.T) {
	keys := newTestKey(t)
	dir, created := newTestVault(t, keys)
	ctx := context.Background()
	ref, err := created.Put(ctx, "subscription", []byte("機密內容"))
	if err != nil {
		t.Fatalf("Put: %v", err)
	}

	copiedDir := filepath.Join(t.TempDir(), "vault")
	copied, err := vault.New(copiedDir, keys)
	if err != nil {
		t.Fatalf("建立複本 vault: %v", err)
	}
	original, err := os.ReadFile(refPath(dir, ref))
	if err != nil {
		t.Fatalf("讀取原密文: %v", err)
	}
	if err := os.WriteFile(refPath(copiedDir, ref), original, 0600); err != nil {
		t.Fatalf("寫入複本密文: %v", err)
	}

	if _, err := copied.Get(ctx, ref); err == nil {
		t.Fatal("相同密文在不同 vault 應無法解密")
	}
}

func TestCiphertextTamperRejected(t *testing.T) {
	dir, created := newTestVault(t, newTestKey(t))
	ctx := context.Background()
	ref, err := created.Put(ctx, "subscription", []byte("機密內容"))
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	path := refPath(dir, ref)
	ciphertext, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("讀取密文: %v", err)
	}
	ciphertext[len(ciphertext)-1] ^= 0x01
	if err := os.WriteFile(path, ciphertext, 0600); err != nil {
		t.Fatalf("寫入竄改密文: %v", err)
	}

	secret, err := created.Get(ctx, ref)
	if err == nil {
		secret.Zero()
		t.Fatal("竄改密文應回錯")
	}
	if bytes.Contains([]byte(err.Error()), []byte("機密內容")) {
		t.Fatal("錯誤不得包含明文")
	}
}

func TestSecretNeverInError(t *testing.T) {
	plaintext := []byte("super-secret-token-12345")
	_, created := newTestVault(t, newTestKey(t))
	ctx := context.Background()
	ref, err := created.Put(ctx, "subscription", plaintext)
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	badRef := vault.Ref(strings.ReplaceAll(string(ref), "vlt_", "bad_"))
	if _, err := created.Get(ctx, badRef); err == nil {
		t.Fatal("不存在的 ref 應回錯")
	} else if strings.Contains(err.Error(), string(plaintext)) {
		t.Fatal("錯誤不得包含明文")
	}
}
