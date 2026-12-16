package files_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/domain/files"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/bus"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

type fakeUsers struct {
	users map[string]protocol.User
}

func (f *fakeUsers) GetUser(_ context.Context, userID string) (protocol.User, error) {
	user, ok := f.users[userID]
	if !ok {
		return protocol.User{}, files.ErrNotFound
	}
	return user, nil
}

func (f *fakeUsers) ActiveUsers(context.Context) ([]protocol.User, error) {
	result := make([]protocol.User, 0, len(f.users))
	for _, user := range f.users {
		result = append(result, user)
	}
	return result, nil
}

type fakeAuthorizer struct {
	allowed bool
}

func (f fakeAuthorizer) CanRead(context.Context, protocol.Principal, string, string) (bool, string) {
	return f.allowed, ""
}

type fakeFS struct {
	clones int
}

func (f *fakeFS) Clone(_ context.Context, src, dst string) error {
	f.clones++
	return copyTreeForTest(src, dst)
}

type fixture struct {
	db     *store.DB
	root   string
	home   string
	users  *fakeUsers
	fs     *fakeFS
	lib    *files.Library
	ctx    context.Context
	cancel context.CancelFunc
}

func newFixture(t *testing.T, userNames ...string) *fixture {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(dir, "db", "alca.sqlite"), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(ctx, []store.MigrationSet{files.Migrations()}); err != nil {
		t.Fatal(err)
	}
	users := &fakeUsers{users: map[string]protocol.User{}}
	for _, name := range userNames {
		userID := "usr_" + name
		users.users[userID] = protocol.User{ID: userID, Name: name, State: "active", UnixUID: uint32(os.Geteuid())}
	}
	filesystem := &fakeFS{}
	lib := files.NewLibrary(db, users, filesystem, dir, fakeAuthorizer{})
	fx := &fixture{db: db, root: dir, users: users, fs: filesystem, lib: lib, ctx: ctx, cancel: cancel}
	t.Cleanup(func() {
		cancel()
		_ = lib.Close()
		_ = db.Close()
	})
	if len(userNames) > 0 {
		fx.home = fx.ensureHome(t, userNames[0])
	}
	return fx
}

func (f *fixture) ensureHome(t *testing.T, name string) string {
	t.Helper()
	home := filepath.Join(f.root, "homes", name)
	for _, rel := range []string{"", "workspace", "library", "library/private", "library/team", "inbox", "bots", ".alca/workspaces"} {
		if err := os.MkdirAll(filepath.Join(home, filepath.FromSlash(rel)), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return home
}

func (f *fixture) principal(name string) protocol.Principal {
	return protocol.Principal{UserID: "usr_" + name, Role: "member", Capabilities: []string{}}
}

func (f *fixture) write(t *testing.T, rel, content string) {
	t.Helper()
	target := filepath.Join(f.home, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) rows(t *testing.T, query string, args ...any) int {
	t.Helper()
	var count int
	if err := f.db.Read(f.ctx).QueryRowContext(f.ctx, query, args...).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestLogicalPathAndSymlinkEscapeDenied(t *testing.T) {
	fx := newFixture(t, "alice")
	fx.write(t, "library/private/note.md", "private")

	outside := filepath.Join(fx.root, "outside.txt")
	if err := os.WriteFile(outside, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	symlink := filepath.Join(fx.home, "library/private/escape.md")
	if err := os.Symlink(outside, symlink); err != nil {
		t.Fatal(err)
	}
	absoluteSymlink := filepath.Join(fx.home, "library/private/absolute.md")
	if err := os.Symlink("/etc/passwd", absoluteSymlink); err != nil {
		t.Fatal(err)
	}

	badPaths := []string{
		"/etc/passwd",
		"../outside.txt",
		"library/private/../../outside.txt",
		"library/private/escape.md",
		"library/private/absolute.md",
		".alca/config",
	}
	for _, logical := range badPaths {
		if _, _, err := fx.lib.Resolve(fx.ctx, "usr_alice", logical); err == nil {
			t.Errorf("Resolve(%q) 應拒絕", logical)
		}
	}

	resolved, area, err := fx.lib.Resolve(fx.ctx, "usr_alice", "library/private/note.md")
	if err != nil || area != "library_private" || !strings.HasPrefix(resolved, fx.home+string(filepath.Separator)) {
		t.Fatalf("合法路徑解析失敗: resolved=%q area=%q err=%v", resolved, area, err)
	}

	reader, err := fx.lib.Open(fx.ctx, fx.principal("alice"), "usr_alice", "library/private/escape.md")
	if err == nil {
		_ = reader.Close()
		t.Fatal("Open 應拒絕 symlink")
	}
}

func TestUploadLimitAndReservedAreas(t *testing.T) {
	fx := newFixture(t, "alice")
	principal := fx.principal("alice")
	tooLarge := bytes.NewReader(make([]byte, (100<<20)+1))
	if _, err := fx.lib.Upload(fx.ctx, principal, "workspace/big.bin", tooLarge, (100<<20)+1); err == nil {
		t.Fatal("超過 100MB 應拒絕")
	}
	for _, dest := range []string{"inbox/note.md", ".alca/config", "/etc/passwd", "../outside", "library/nope.md"} {
		if _, err := fx.lib.Upload(fx.ctx, principal, dest, strings.NewReader("x"), 1); err == nil {
			t.Errorf("Upload(%q) 應拒絕", dest)
		}
	}

	entry, err := fx.lib.Upload(fx.ctx, principal, "library/private/ok.md", strings.NewReader("hello"), 5)
	if err != nil {
		t.Fatal(err)
	}
	if entry.Area != "library_private" || entry.Size != 5 || len(entry.SHA256) != 64 {
		t.Fatalf("上傳結果不正確: %+v", entry)
	}
	if count := fx.rows(t, "SELECT COUNT(*) FROM files_file_index WHERE user_id = ? AND path = ?", "usr_alice", "library/private/ok.md"); count != 1 {
		t.Fatalf("索引未更新: count=%d", count)
	}
}

func TestEnsureHomeReplay(t *testing.T) {
	fx := newFixture(t, "alice")
	user := fx.users.users["usr_alice"]
	user.Name = "replayed"
	fx.users.users["usr_alice"] = user
	home := filepath.Join(fx.root, "homes", "replayed")
	for _, rel := range []string{"", "workspace", "library/private", "library/team", "inbox"} {
		if err := os.MkdirAll(filepath.Join(home, filepath.FromSlash(rel)), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for range 3 {
		if err := fx.lib.EnsureHome(fx.ctx, "usr_alice"); err != nil {
			t.Fatalf("EnsureHome 回放應成功: %v", err)
		}
	}
	if _, err := os.Stat(filepath.Join(home, ".alca", "workspaces")); err != nil {
		t.Fatalf("缺少 workspaces 目錄: %v", err)
	}
}

func TestSubscribeCreatedEnsuresHome(t *testing.T) {
	fx := newFixture(t, "bob")
	busInstance := bus.New()
	client := busInstance.For("files")
	if err := fx.lib.SubscribeCreated(client); err != nil {
		t.Fatal(err)
	}
	payload, err := bus.MarshalPayload(bus.UserCreatedEvent{UserID: "usr_bob", UnixUser: "bob"})
	if err != nil {
		t.Fatal(err)
	}
	event, err := bus.NewEvent(bus.UserCreated, []string{"usr_bob"}, payload)
	if err != nil {
		t.Fatal(err)
	}
	publisher := busInstance.For("identity")
	if err := publisher.Publish(fx.ctx, event); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(fx.root, "homes", "bob", ".alca", "workspaces")); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("user.created 沒有建立家目錄配置")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestAuthorizerDeniesCrossOwner(t *testing.T) {
	fx := newFixture(t, "alice", "bob")
	fx.ensureHome(t, "bob")
	fx.write(t, "library/private/note.md", "private")
	fx.lib = files.NewLibrary(fx.db, fx.users, fx.fs, fx.root, fakeAuthorizer{allowed: false})

	if _, err := fx.lib.Open(fx.ctx, fx.principal("bob"), "usr_alice", "library/private/note.md"); !errors.Is(err, files.ErrNotFound) {
		t.Fatalf("跨人讀取應 deny，實際 %v", err)
	}
	fx.lib = files.NewLibrary(fx.db, fx.users, fx.fs, fx.root, fakeAuthorizer{allowed: true})
	reader, err := fx.lib.Open(fx.ctx, fx.principal("bob"), "usr_alice", "library/private/note.md")
	if err != nil {
		t.Fatal(err)
	}
	content, err := io.ReadAll(reader)
	_ = reader.Close()
	if err != nil || string(content) != "private" {
		t.Fatalf("授權後讀取失敗: content=%q err=%v", content, err)
	}
}

func TestDatabaseConstraints(t *testing.T) {
	fx := newFixture(t, "alice")
	if _, err := fx.db.Read(fx.ctx).ExecContext(fx.ctx, `INSERT INTO files_file_index(user_id, path, size, mtime, sha256, area, indexed_at) VALUES('u','p',0,'t','s','x','t')`); err == nil {
		t.Fatal("file_index area 應受檢查")
	}
	if _, err := fx.db.Read(fx.ctx).ExecContext(fx.ctx, `INSERT INTO files_workspace_versions(version, owner_user_id, logical_path, manifest_sha256, manifest_json, created_at) VALUES('v','u','','','','')`); err == nil {
		t.Fatal("workspace version 應不接受空白欄位")
	}
}

func copyTreeForTest(src, dst string) error {
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dst, info.Mode().Perm()|0o700); err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		srcPath := filepath.Join(src, entry.Name())
		dstPath := filepath.Join(dst, entry.Name())
		entryInfo, err := os.Lstat(srcPath)
		if err != nil {
			return err
		}
		if entryInfo.IsDir() {
			if err := copyTreeForTest(srcPath, dstPath); err != nil {
				return err
			}
			continue
		}
		data, err := os.ReadFile(srcPath)
		if err != nil {
			return err
		}
		if err := os.WriteFile(dstPath, data, entryInfo.Mode().Perm()|0o600); err != nil {
			return err
		}
	}
	return nil
}

func (*fakeFS) MemberAccess(context.Context, string, uint32, bool) error { return nil }
