package files_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"github.com/ihsieh31/alca-bots/server/internal/domain/files"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/host"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkspaceUploadFreezesDirectory(t *testing.T) {
	fx := newFixture(t, "alice")
	entry, err := fx.lib.Upload(fx.ctx, fx.principal("alice"), "workspace/nested/review.diff", strings.NewReader("diff"), 4)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := fx.lib.Workspace(fx.ctx, "usr_alice", entry.WorkspaceVersion)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(ws.Root, "nested/review.diff"))
	if err != nil || string(data) != "diff" {
		t.Fatalf("版本應含剛上傳檔案：%q %v", data, err)
	}
}

func TestFrozenWorkspaceWritesTrustedManifest(t *testing.T) {
	fx := newFixture(t, "alice")
	fx.write(t, "workspace/task.txt", "ok")
	ws, err := fx.lib.FreezeWorkspace(fx.ctx, fx.principal("alice"), "workspace")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(ws.Root, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	if hex.EncodeToString(sum[:]) != ws.ManifestSHA256 {
		t.Fatal("磁碟 manifest 與可信 hash 不符")
	}
	var manifest struct {
		Version string `json:"version"`
		Files   []struct {
			Name string `json:"name"`
		} `json:"files"`
	}
	if json.Unmarshal(raw, &manifest) != nil || manifest.Version != ws.Version || len(manifest.Files) != 1 || manifest.Files[0].Name != "task.txt" {
		t.Fatal("manifest 契約不符")
	}
}

func TestFilesVersionPassesWorkerVerificationAndRejectsTampering(t *testing.T) {
	for _, empty := range []bool{false, true} {
		t.Run(map[bool]string{false: "含檔案", true: "空工作區"}[empty], func(t *testing.T) {
			fx := newFixture(t, "alice")
			library := files.NewLibrary(fx.db, fx.users, host.NewFS(), fx.root, fakeAuthorizer{})
			if !empty {
				fx.write(t, "workspace/nested/task.txt", "ok")
			}
			ws, err := library.FreezeWorkspace(fx.ctx, fx.principal("alice"), "workspace")
			if err != nil {
				t.Fatal(err)
			}
			if err := host.VerifyFrozenWorkspace(ws.Root, ws.Version, ws.ManifestSHA256); err != nil {
				t.Fatalf("files 產物必須通過真 worker 驗證：%v", err)
			}
			if !empty {
				name := filepath.Join(ws.Root, "nested/task.txt")
				if err := os.Chmod(name, 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(name, []byte("NO"), 0o600); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.WriteFile(filepath.Join(ws.Root, "extra.txt"), []byte("extra"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := host.VerifyFrozenWorkspace(ws.Root, ws.Version, ws.ManifestSHA256); err == nil {
				t.Fatal("竄改後 worker 驗證必須失敗")
			}
		})
	}
}
