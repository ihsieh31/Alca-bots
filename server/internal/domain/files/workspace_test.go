package files_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ihsieh31/alca-bots/server/internal/domain/files"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

func TestFrozenVersionSurvivesWorkspaceChange(t *testing.T) {
	fx := newFixture(t, "alice")
	fx.write(t, "workspace/shared/note.md", "original")
	principal := fx.principal("alice")

	frozen, err := fx.lib.FreezeWorkspace(fx.ctx, principal, "workspace/shared")
	if err != nil {
		t.Fatal(err)
	}
	if frozen.Root == "" || strings.Contains(string(mustJSON(t, frozen)), frozen.Root) {
		t.Fatal("Workspace.Root 不可進 JSON")
	}
	if f := fx.rows(t, "SELECT COUNT(*) FROM files_workspace_versions WHERE owner_user_id = ? AND version = ?", "usr_alice", frozen.Version); f != 1 {
		t.Fatalf("版本Row count=%d", f)
	}

	fx.write(t, "workspace/shared/note.md", "changed")
	if err := os.WriteFile(filepath.Join(fx.home, "workspace", "shared", "new.md"), []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	again, err := fx.lib.FreezeWorkspace(fx.ctx, principal, "workspace/shared")
	if err != nil {
		t.Fatal(err)
	}
	if again.Version == frozen.Version {
		t.Fatal("工作區變更後應產生新版本")
	}

	current, err := fx.lib.Workspace(fx.ctx, "usr_alice", frozen.Version)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(current.Root, "note.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "original" {
		t.Fatalf("凍結版本被改動: %q", data)
	}
	if err := os.WriteFile(filepath.Join(current.Root, "note.md"), []byte("tamper"), 0o600); err == nil {
		t.Fatal("唯讀版本應拒絕寫入")
	}
}

func TestWorkspaceOwnerIsolation(t *testing.T) {
	fx := newFixture(t, "alice", "bob")
	fx.ensureHome(t, "bob")
	fx.write(t, "workspace/shared/note.md", "alice")
	frozen, err := fx.lib.FreezeWorkspace(fx.ctx, fx.principal("alice"), "workspace/shared")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.lib.Workspace(fx.ctx, "usr_bob", frozen.Version); !errors.Is(err, files.ErrNotFound) {
		t.Fatalf("不同 owner 不得查到版本，實際 err=%v", err)
	}

	bobHome := filepath.Join(fx.root, "homes", "bob")
	if err := os.MkdirAll(filepath.Join(bobHome, "workspace", "shared"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bobHome, "workspace", "shared", "note.md"), []byte("bob"), 0o600); err != nil {
		t.Fatal(err)
	}
	bobVersion, err := fx.lib.FreezeWorkspace(fx.ctx, fx.principal("bob"), "workspace/shared")
	if err != nil || bobVersion.Version == frozen.Version || bobVersion.OwnerUserID != "usr_bob" {
		t.Fatalf("相同內容也應依 owner 隔離: version=%+v err=%v", bobVersion, err)
	}
}

func TestWorkspaceDefaultEmptyHasContentHash(t *testing.T) {
	fx := newFixture(t, "alice")
	workspace, err := fx.lib.FreezeWorkspace(fx.ctx, fx.principal("alice"), "workspace/empty")
	if err != nil {
		t.Fatal(err)
	}
	if workspace.Version == "" || workspace.ManifestSHA256 == "" {
		t.Fatalf("空工作區也應有內容 hash: %+v", workspace)
	}
	again, err := fx.lib.FreezeWorkspace(fx.ctx, fx.principal("alice"), "workspace/empty")
	if err != nil || again.Version != workspace.Version {
		t.Fatalf("相同內容版本應穩定: %+v err=%v", again, err)
	}
}

func TestBotFilesReadAllowlist(t *testing.T) {
	fx := newFixture(t, "alice")
	fx.write(t, "bots/main/persona.md", "persona")
	fx.write(t, "bots/main/memory.md", "memory")
	fx.write(t, "bots/main/team-notes.md", "notes")
	fx.write(t, "bots/main/secret.txt", "secret")
	if err := fx.lib.EnsureBotFiles(fx.ctx, "usr_alice", "main"); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"persona.md": "persona", "memory.md": "memory", "team-notes.md": "notes"} {
		content, err := fx.lib.ReadBotFile(fx.ctx, "usr_alice", "main", name)
		if err != nil || string(content) != want {
			t.Fatalf("ReadBotFile(%s)=%q err=%v", name, content, err)
		}
	}
	if _, err := fx.lib.ReadBotFile(fx.ctx, "usr_alice", "main", "secret.txt"); err == nil {
		t.Fatal("ReadBotFile 只允許三種檔案")
	}
}

func mustJSON(t *testing.T, value protocol.Workspace) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
