package files_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/domain/files"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/bus"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/host"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

type deliveryACLCall struct {
	path    string
	entries []string
}

type deliveryFakeAccounts struct {
	acls []deliveryACLCall
	err  error
}

func (f *deliveryFakeAccounts) CreateUser(context.Context, string) (host.UnixUser, error) {
	return host.UnixUser{}, nil
}

func (f *deliveryFakeAccounts) DisableUser(context.Context, string) error { return nil }

func (f *deliveryFakeAccounts) DeleteUser(context.Context, string) error { return nil }

func (f *deliveryFakeAccounts) SetACL(_ context.Context, path string, acl host.ACL) error {
	if f.err != nil {
		return f.err
	}
	f.acls = append(f.acls, deliveryACLCall{path: path, entries: append([]string(nil), acl.Entries...)})
	return nil
}

func (f *deliveryFakeAccounts) EnsureWorker(context.Context, string) error { return nil }

func (f *deliveryFakeAccounts) StopWorker(context.Context, string) error { return nil }

func newDeliveryTest(t *testing.T, userNames ...string) (*fixture, *files.Deliveries, *deliveryFakeAccounts, *bus.Bus) {
	t.Helper()
	fx := newFixture(t, userNames...)
	for _, name := range userNames[1:] {
		fx.ensureHome(t, name)
	}
	t.Cleanup(func() {
		makeTreeWritable(fx.root)
	})
	accounts := &deliveryFakeAccounts{}
	busInstance := bus.New()
	deliveries := files.NewDeliveries(fx.db, fx.lib, host.NewFS(), accounts, busInstance.For("files"))
	return fx, deliveries, accounts, busInstance
}

func makeTreeWritable(root string) {
	_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if entry.IsDir() {
			_ = os.Chmod(path, 0o700)
		} else {
			_ = os.Chmod(path, 0o600)
		}
		return nil
	})
}

func homeDir(fx *fixture, name string) string {
	return filepath.Join(fx.root, "homes", name)
}

func writeInHome(t *testing.T, fx *fixture, name, rel, content string) {
	t.Helper()
	target := filepath.Join(homeDir(fx, name), filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func sha256Hex(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func waitForBusEvent(t *testing.T, events <-chan bus.Event) bus.Event {
	t.Helper()
	select {
	case ev := <-events:
		return ev
	case <-time.After(2 * time.Second):
		t.Fatal("等待 bus 事件逾時")
		return bus.Event{}
	}
}

func assertACLContains(t *testing.T, entries []string, prefix string) {
	t.Helper()
	for _, entry := range entries {
		if strings.HasPrefix(entry, prefix) {
			return
		}
	}
	t.Fatalf("ACL 缺少 %q: %+v", prefix, entries)
}

func TestStageIdempotentAndSelectionConflict(t *testing.T) {
	fx, deliveries, _, _ := newDeliveryTest(t, "alice", "bob")
	fx.write(t, "library/private/a.txt", "alpha")
	fx.write(t, "library/private/b.txt", "beta")

	first, err := deliveries.StageDelivery(fx.ctx, "usr_alice", "usr_bob", "req_idem", []string{
		"library/private/b.txt",
		"library/private/a.txt",
		"library/private/b.txt",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 2 {
		t.Fatalf("manifest 應有 2 個檔案: %+v", first)
	}
	if first[0].Name != "a.txt" || first[0].SHA256 != sha256Hex("alpha") || first[0].Size != int64(len("alpha")) {
		t.Fatalf("manifest[0] 不符: %+v", first[0])
	}
	if first[1].Name != "b.txt" || first[1].SHA256 != sha256Hex("beta") || first[1].Size != int64(len("beta")) {
		t.Fatalf("manifest[1] 不符: %+v", first[1])
	}

	second, err := deliveries.StageDelivery(fx.ctx, "usr_alice", "usr_bob", "req_idem", []string{
		"library/private/a.txt",
		"library/private/b.txt",
	})
	if err != nil {
		t.Fatalf("相同 selection 重送應成功: %v", err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("重送 manifest 不同: first=%+v second=%+v", first, second)
	}

	if _, err := deliveries.StageDelivery(fx.ctx, "usr_alice", "usr_bob", "req_idem", []string{"library/private/a.txt"}); !errors.Is(err, files.ErrConflict) {
		t.Fatalf("同 request 不同 selection 應回 ErrConflict，實際 %v", err)
	}
	if _, err := deliveries.StageDelivery(fx.ctx, "usr_alice", "usr_alice", "req_idem", []string{"library/private/a.txt", "library/private/b.txt"}); !errors.Is(err, files.ErrConflict) {
		t.Fatalf("同 request 不同收件者應回 ErrConflict，實際 %v", err)
	}

	staged, err := deliveries.Staged(fx.ctx)
	if err != nil {
		t.Fatal(err)
	}
	wantStaged := []files.StagedDelivery{{RequestID: "req_idem", FromUserID: "usr_alice", ToUserID: "usr_bob"}}
	if !reflect.DeepEqual(staged, wantStaged) {
		t.Fatalf("Staged 不符: got=%+v want=%+v", staged, wantStaged)
	}
	if count := fx.rows(t, "SELECT COUNT(*) FROM files_delivery_stages WHERE request_id = ?", "req_idem"); count != 1 {
		t.Fatalf("應只有一列交付，實際 %d", count)
	}
}

func TestPublishRetryAfterRenameCrash(t *testing.T) {
	fx, deliveries, _, busInstance := newDeliveryTest(t, "alice", "bob")
	fx.write(t, "library/private/report.txt", "report-v1")

	gateway := busInstance.For("gateway")
	events := make(chan bus.Event, 4)
	unsub, err := gateway.Subscribe([]bus.EventType{bus.FileDelivered}, func(_ context.Context, ev bus.Event) {
		events <- ev
	}, bus.SubOptions{Capacity: 4})
	if err != nil {
		t.Fatal(err)
	}
	defer unsub()

	if _, err := deliveries.StageDelivery(fx.ctx, "usr_alice", "usr_bob", "req_crash", []string{"library/private/report.txt"}); err != nil {
		t.Fatal(err)
	}
	if err := fx.db.Write(fx.ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(fx.ctx, `
			CREATE TRIGGER fail_publish_once
			BEFORE UPDATE ON files_delivery_stages
			WHEN NEW.state = 'published'
			BEGIN
				SELECT RAISE(ABORT, '注入公開狀態更新失敗');
			END`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if err := deliveries.PublishDelivery(fx.ctx, "usr_bob", "req_crash"); err == nil {
		t.Fatal("第一次公開應因 DB 更新失敗而回錯")
	}

	bobHome := homeDir(fx, "bob")
	publishedDir := filepath.Join(bobHome, "inbox", "usr_alice", "req_crash")
	stagingDir := filepath.Join(bobHome, ".alca", "delivery-staging", "req_crash")
	if info, err := os.Stat(publishedDir); err != nil || !info.IsDir() {
		t.Fatalf("rename 後應有公開目錄: info=%v err=%v", info, err)
	}
	if _, err := os.Stat(stagingDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staging 應已搬走，實際 err=%v", err)
	}
	if count := fx.rows(t, "SELECT COUNT(*) FROM files_delivery_stages WHERE request_id = ? AND state = 'staged'", "req_crash"); count != 1 {
		t.Fatalf("狀態應仍為 staged，count=%d", count)
	}
	if len(events) != 0 {
		t.Fatal("狀態尚未提交前不應發 file.delivered")
	}

	if err := fx.db.Write(fx.ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(fx.ctx, `DROP TRIGGER fail_publish_once`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if err := deliveries.PublishDelivery(fx.ctx, "usr_bob", "req_crash"); err != nil {
		t.Fatalf("重試公開應成功: %v", err)
	}
	if count := fx.rows(t, "SELECT COUNT(*) FROM files_delivery_stages WHERE request_id = ? AND state = 'published'", "req_crash"); count != 1 {
		t.Fatalf("狀態應為 published，count=%d", count)
	}

	ev := waitForBusEvent(t, events)
	var payload bus.FileDeliveredEvent
	if err := json.Unmarshal(ev.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.ToUser != "usr_bob" || payload.FromUser != "usr_alice" || payload.Path != "inbox/usr_alice/req_crash" {
		t.Fatalf("file.delivered payload 不符: %+v", payload)
	}
	if strings.Contains(payload.Path, fx.root) || filepath.IsAbs(payload.Path) {
		t.Fatalf("file.delivered path 只可為邏輯路徑: %q", payload.Path)
	}

	reader, err := deliveries.OpenDelivery(fx.ctx, "usr_bob", "req_crash", "report.txt", sha256Hex("report-v1"))
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(reader)
	closeErr := reader.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("讀取交付失敗: read=%v close=%v", err, closeErr)
	}
	if string(data) != "report-v1" {
		t.Fatalf("交付內容不符: %q", data)
	}
}

func TestSourceChangeDoesNotChangeDelivery(t *testing.T) {
	fx, deliveries, _, _ := newDeliveryTest(t, "alice", "bob")
	fx.write(t, "library/private/note.txt", "original-content")

	manifest, err := deliveries.StageDelivery(fx.ctx, "usr_alice", "usr_bob", "req_frozen", []string{"library/private/note.txt"})
	if err != nil {
		t.Fatal(err)
	}
	if len(manifest) != 1 || manifest[0].SHA256 != sha256Hex("original-content") {
		t.Fatalf("初始 manifest 不符: %+v", manifest)
	}

	fx.write(t, "library/private/note.txt", "changed-content")
	again, err := deliveries.StageDelivery(fx.ctx, "usr_alice", "usr_bob", "req_frozen", []string{"library/private/note.txt"})
	if err != nil {
		t.Fatalf("來源改變後重送應仍冪等成功: %v", err)
	}
	if !reflect.DeepEqual(manifest, again) {
		t.Fatalf("來源改變不應改變 manifest: first=%+v again=%+v", manifest, again)
	}

	if err := os.Remove(filepath.Join(homeDir(fx, "alice"), "library", "private", "note.txt")); err != nil {
		t.Fatal(err)
	}
	againAfterDelete, err := deliveries.StageDelivery(fx.ctx, "usr_alice", "usr_bob", "req_frozen", []string{"library/private/note.txt"})
	if err != nil {
		t.Fatalf("來源移除後重送應仍冪等成功: %v", err)
	}
	if !reflect.DeepEqual(manifest, againAfterDelete) {
		t.Fatalf("來源移除不應改變 manifest: %+v", againAfterDelete)
	}

	if err := deliveries.PublishDelivery(fx.ctx, "usr_bob", "req_frozen"); err != nil {
		t.Fatal(err)
	}
	reader, err := deliveries.OpenDelivery(fx.ctx, "usr_bob", "req_frozen", "note.txt", manifest[0].SHA256)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(reader)
	closeErr := reader.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("讀取交付失敗: read=%v close=%v", err, closeErr)
	}
	if string(data) != "original-content" {
		t.Fatalf("交付應保留原內容，實際 %q", data)
	}

	fx.write(t, "library/private/note.txt", "new-content")
	fresh, err := deliveries.StageDelivery(fx.ctx, "usr_alice", "usr_bob", "req_fresh", []string{"library/private/note.txt"})
	if err != nil {
		t.Fatal(err)
	}
	if fresh[0].SHA256 != sha256Hex("new-content") {
		t.Fatalf("新 request 應使用新內容: %+v", fresh)
	}
}

func TestOpenRejectsWrongHashAndTraversal(t *testing.T) {
	fx, deliveries, _, _ := newDeliveryTest(t, "alice", "bob")
	fx.write(t, "library/private/sub/report.txt", "approved-body")

	manifest, err := deliveries.StageDelivery(fx.ctx, "usr_alice", "usr_bob", "req_open", []string{"library/private/sub/report.txt"})
	if err != nil {
		t.Fatal(err)
	}
	if len(manifest) != 1 || manifest[0].Name != "report.txt" {
		t.Fatalf("manifest 顯示名不應含路徑: %+v", manifest)
	}

	if _, err := deliveries.OpenDelivery(fx.ctx, "usr_bob", "req_open", "report.txt", manifest[0].SHA256); !errors.Is(err, files.ErrNotFound) {
		t.Fatalf("尚未公開應回 ErrNotFound，實際 %v", err)
	}
	if err := deliveries.PublishDelivery(fx.ctx, "usr_bob", "req_open"); err != nil {
		t.Fatal(err)
	}

	if _, err := deliveries.OpenDelivery(fx.ctx, "usr_bob", "req_open", "report.txt", strings.Repeat("0", 64)); !errors.Is(err, files.ErrConflict) {
		t.Fatalf("錯誤雜湊應回 ErrConflict，實際 %v", err)
	}

	badNames := []string{
		"",
		".",
		"..",
		"../report.txt",
		"sub/report.txt",
		`sub\report.txt`,
		".hidden",
		"report.txt/",
		"report.txt\x00",
		"missing.txt",
	}
	for _, name := range badNames {
		reader, err := deliveries.OpenDelivery(fx.ctx, "usr_bob", "req_open", name, manifest[0].SHA256)
		if err == nil {
			_ = reader.Close()
			t.Errorf("OpenDelivery(name=%q) 應拒絕", name)
		}
	}

	reader, err := deliveries.OpenDelivery(fx.ctx, "usr_bob", "req_open", "report.txt", manifest[0].SHA256)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if err := reader.Close(); err != nil {
		t.Fatalf("關閉交付失敗: %v", err)
	}
	if err := reader.Close(); err != nil {
		t.Fatalf("重複關閉交付應為 no-op: %v", err)
	}
	if string(data) != "approved-body" {
		t.Fatalf("交付內容不符: %q", data)
	}

	publishedFile := filepath.Join(homeDir(fx, "bob"), "inbox", "usr_alice", "req_open", "report.txt")
	if err := os.Chmod(filepath.Dir(publishedFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(publishedFile, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(publishedFile, []byte("tampered-body"), 0o600); err != nil {
		t.Fatal(err)
	}
	reader, err = deliveries.OpenDelivery(fx.ctx, "usr_bob", "req_open", "report.txt", manifest[0].SHA256)
	if err == nil {
		_ = reader.Close()
		t.Fatal("公開檔案被篡改後應拒絕下載")
	}
	if !errors.Is(err, files.ErrConflict) {
		t.Fatalf("篡改應回 ErrConflict，實際 %v", err)
	}
}

func TestDiscardOnlyStaged(t *testing.T) {
	fx, deliveries, _, _ := newDeliveryTest(t, "alice", "bob")
	fx.write(t, "library/private/one.txt", "one")
	fx.write(t, "library/private/two.txt", "two")

	if _, err := deliveries.StageDelivery(fx.ctx, "usr_alice", "usr_bob", "req_keep", []string{"library/private/one.txt"}); err != nil {
		t.Fatal(err)
	}
	if _, err := deliveries.StageDelivery(fx.ctx, "usr_alice", "usr_bob", "req_drop", []string{"library/private/two.txt"}); err != nil {
		t.Fatal(err)
	}
	if err := deliveries.PublishDelivery(fx.ctx, "usr_bob", "req_keep"); err != nil {
		t.Fatal(err)
	}

	staged, err := deliveries.Staged(fx.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(staged) != 1 || staged[0].RequestID != "req_drop" {
		t.Fatalf("Staged 應只列尚未公開的交付: %+v", staged)
	}

	if err := deliveries.DiscardDelivery(fx.ctx, "usr_bob", "req_keep"); err != nil {
		t.Fatalf("Discard 已公開交付應為 no-op: %v", err)
	}
	if _, err := os.Stat(filepath.Join(homeDir(fx, "bob"), "inbox", "usr_alice", "req_keep", "one.txt")); err != nil {
		t.Fatalf("已公開檔案不應被刪除: %v", err)
	}
	reader, err := deliveries.OpenDelivery(fx.ctx, "usr_bob", "req_keep", "one.txt", sha256Hex("one"))
	if err != nil {
		t.Fatalf("已公開交付仍應可讀: %v", err)
	}
	_ = reader.Close()

	if err := deliveries.DiscardDelivery(fx.ctx, "usr_bob", "req_drop"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(homeDir(fx, "bob"), ".alca", "delivery-staging", "req_drop")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("暫存目錄應被清掉: %v", err)
	}
	if count := fx.rows(t, "SELECT COUNT(*) FROM files_delivery_stages WHERE request_id = ?", "req_drop"); count != 0 {
		t.Fatalf("暫存交付列應被清掉: count=%d", count)
	}
	if err := deliveries.DiscardDelivery(fx.ctx, "usr_bob", "req_drop"); err != nil {
		t.Fatalf("重複 Discard 應為 no-op: %v", err)
	}
	if err := deliveries.DiscardDelivery(fx.ctx, "usr_bob", "req_unknown"); err != nil {
		t.Fatalf("Discard 不存在的交付應為 no-op: %v", err)
	}
	if _, err := deliveries.StageDelivery(fx.ctx, "usr_alice", "usr_bob", "req_drop", []string{"library/private/two.txt"}); err != nil {
		t.Fatalf("Discard 後應可重新 stage: %v", err)
	}
}

func TestStageDisplayNamesAndRejectsInvalidSelection(t *testing.T) {
	fx, deliveries, _, _ := newDeliveryTest(t, "alice", "bob")
	fx.write(t, "library/private/x/report.txt", "x-report")
	fx.write(t, "library/private/y/report.txt", "y-report")
	fx.write(t, "library/private/unique.md", "unique")
	fx.write(t, "library/private/CON.txt", "reserved")
	fx.write(t, "workspace/shared/ws.txt", "workspace")
	outside := filepath.Join(fx.root, "outside.txt")
	if err := os.WriteFile(outside, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(fx.home, "library", "private", "link.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(fx.home, "library", "team"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fx.home, "library", "team", "secret.txt"), []byte("team"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../team", filepath.Join(fx.home, "library", "private", "linkdir")); err != nil {
		t.Fatal(err)
	}

	manifest, err := deliveries.StageDelivery(fx.ctx, "usr_alice", "usr_bob", "req_names", []string{
		"library/private/y/report.txt",
		"library/private/x/report.txt",
		"library/private/unique.md",
	})
	if err != nil {
		t.Fatal(err)
	}
	byName := make(map[string]protocol.FileHash, len(manifest))
	for _, item := range manifest {
		byName[item.Name] = item
	}
	if len(byName) != 3 {
		t.Fatalf("應有三個不同顯示名: %+v", manifest)
	}
	if byName["1-report.txt"].SHA256 != sha256Hex("x-report") || byName["2-report.txt"].SHA256 != sha256Hex("y-report") {
		t.Fatalf("同 basename 應依排序加穩定索引前綴: %+v", manifest)
	}
	if byName["unique.md"].SHA256 != sha256Hex("unique") {
		t.Fatalf("唯一檔名不應加前綴: %+v", manifest)
	}
	for _, item := range manifest {
		if strings.ContainsAny(item.Name, `/\`) {
			t.Fatalf("顯示名不可含路徑: %q", item.Name)
		}
	}

	badSelections := [][]string{
		{},
		{""},
		{"workspace/shared/ws.txt"},
		{"inbox/foo.txt"},
		{"../outside.txt"},
		{"/etc/passwd"},
		{"library/private/link.txt"},
		{"library/private/linkdir/secret.txt"},
		{"library/private/CON.txt"},
		{"library/private/.hidden"},
	}
	for index, paths := range badSelections {
		requestID := fmt.Sprintf("req_bad_%d", index)
		if _, err := deliveries.StageDelivery(fx.ctx, "usr_alice", "usr_bob", requestID, paths); err == nil {
			t.Errorf("StageDelivery(%v) 應拒絕", paths)
		}
	}
}

func TestPublishAppliesReadOnlyAndACL(t *testing.T) {
	fx, deliveries, accounts, _ := newDeliveryTest(t, "alice", "bob")
	fx.write(t, "library/private/report.txt", "acl-body")
	manifest, err := deliveries.StageDelivery(fx.ctx, "usr_alice", "usr_bob", "req_acl", []string{"library/private/report.txt"})
	if err != nil {
		t.Fatal(err)
	}
	if err := deliveries.PublishDelivery(fx.ctx, "usr_bob", "req_acl"); err != nil {
		t.Fatal(err)
	}

	publishedDir := filepath.Join(homeDir(fx, "bob"), "inbox", "usr_alice", "req_acl")
	publishedFile := filepath.Join(publishedDir, manifest[0].Name)
	dirInfo, err := os.Stat(publishedDir)
	if err != nil {
		t.Fatal(err)
	}
	if dirInfo.Mode().Perm() != 0o555 {
		t.Fatalf("交付目錄權限應為 0555，實際 %o", dirInfo.Mode().Perm())
	}
	fileInfo, err := os.Stat(publishedFile)
	if err != nil {
		t.Fatal(err)
	}
	if fileInfo.Mode().Perm() != 0o444 {
		t.Fatalf("交付檔案權限應為 0444，實際 %o", fileInfo.Mode().Perm())
	}

	var sawDir, sawFile bool
	for _, call := range accounts.acls {
		if call.path == publishedDir {
			sawDir = true
			assertACLContains(t, call.entries, "user:alca-bob allow read")
			assertACLContains(t, call.entries, "user:_alca allow read,write")
		}
		if call.path == publishedFile {
			sawFile = true
			assertACLContains(t, call.entries, "user:alca-bob allow read,readattr,readextattr")
			assertACLContains(t, call.entries, "user:_alca allow read,write")
		}
		for _, entry := range call.entries {
			if strings.HasPrefix(entry, "user:alca-bob ") && strings.Contains(entry, "write") {
				t.Fatalf("收件者 ACL 不可包含 write: %q", entry)
			}
		}
	}
	if !sawDir || !sawFile {
		t.Fatalf("應對公開目錄與檔案設定 ACL: %+v", accounts.acls)
	}
}

func TestOpenRejectsSymlinkSubstitution(t *testing.T) {
	fx, deliveries, _, _ := newDeliveryTest(t, "alice", "bob")
	fx.write(t, "library/private/report.txt", "original")
	if _, err := deliveries.StageDelivery(fx.ctx, "usr_alice", "usr_bob", "req_link", []string{"library/private/report.txt"}); err != nil {
		t.Fatal(err)
	}
	if err := deliveries.PublishDelivery(fx.ctx, "usr_bob", "req_link"); err != nil {
		t.Fatal(err)
	}
	publishedFile := filepath.Join(homeDir(fx, "bob"), "inbox", "usr_alice", "req_link", "report.txt")
	if err := os.Chmod(filepath.Dir(publishedFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(publishedFile); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(fx.root, "outside.txt")
	if err := os.WriteFile(outside, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, publishedFile); err != nil {
		t.Fatal(err)
	}
	if _, err := deliveries.OpenDelivery(fx.ctx, "usr_bob", "req_link", "report.txt", sha256Hex("original")); err == nil {
		t.Fatal("公開檔案被替換成 symlink 時應拒絕")
	}
}

func TestPublishRejectsSymlinkInbox(t *testing.T) {
	fx, deliveries, _, _ := newDeliveryTest(t, "alice", "bob")
	fx.write(t, "library/private/report.txt", "original")
	if _, err := deliveries.StageDelivery(fx.ctx, "usr_alice", "usr_bob", "req_inbox_link", []string{"library/private/report.txt"}); err != nil {
		t.Fatal(err)
	}
	bobHome := homeDir(fx, "bob")
	if err := os.Rename(filepath.Join(bobHome, "inbox"), filepath.Join(bobHome, "inbox-real")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("inbox-real", filepath.Join(bobHome, "inbox")); err != nil {
		t.Fatal(err)
	}
	if err := deliveries.PublishDelivery(fx.ctx, "usr_bob", "req_inbox_link"); err == nil {
		t.Fatal("inbox 被替換成 symlink 時應拒絕公開")
	}
}

func TestMigrationsDeliveryCreatesSchema(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "alca.sqlite"), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Migrate(ctx, []store.MigrationSet{files.MigrationsDelivery()}); err != nil {
		t.Fatalf("MigrationsDelivery 遷移失敗: %v", err)
	}
	var count int
	if err := db.Read(ctx).QueryRowContext(ctx, `SELECT COUNT(*) FROM files_delivery_stages`).Scan(&count); err != nil {
		t.Fatalf("MigrationsDelivery 應建立 files_delivery_stages: %v", err)
	}
	if err := db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO files_delivery_stages(request_id, from_user_id, to_user_id, selection_hash, files_json, state, created_at)
			VALUES('req_bad', 'usr_a', 'usr_b', 'hash', '[]', 'invalid', '2026-12-17T00:00:00Z')`)
		return err
	}); err == nil {
		t.Fatal("state CHECK 應拒絕未知狀態")
	}
}
