package store_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
)

func openTestDB(t *testing.T, opts store.Options) (*store.DB, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "db", "alca.sqlite")
	db, err := store.Open(path, opts)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db, path
}

func createItemsTable(t *testing.T, db *store.DB) {
	t.Helper()
	ctx := context.Background()
	if err := db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS test_items(
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			value TEXT NOT NULL
		)`)
		return err
	}); err != nil {
		t.Fatalf("建立測試表: %v", err)
	}
}

func countItems(t *testing.T, db *store.DB, where string, args ...any) int {
	t.Helper()
	query := `SELECT COUNT(*) FROM test_items`
	if where != "" {
		query += ` WHERE ` + where
	}
	var count int
	if err := db.Read(context.Background()).QueryRowContext(context.Background(), query, args...).Scan(&count); err != nil {
		t.Fatalf("查詢筆數: %v", err)
	}
	return count
}

func assertMode0600(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Errorf("%s 權限 = %04o，期望 0600", path, got)
	}
}

func TestConcurrentFiftyWrites(t *testing.T) {
	db, path := openTestDB(t, store.Options{ReadConnections: 4, QueueSize: 16})
	ctx := context.Background()
	createItemsTable(t, db)

	assertMode0600(t, path)
	var foreignKeys int
	if err := db.Read(ctx).QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&foreignKeys); err != nil {
		t.Fatalf("讀取 read pool foreign_keys: %v", err)
	}
	if foreignKeys != 1 {
		t.Fatalf("read pool foreign_keys = %d，期望 1", foreignKeys)
	}
	var busyTimeout int
	if err := db.Read(ctx).QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&busyTimeout); err != nil {
		t.Fatalf("讀取 read pool busy_timeout: %v", err)
	}
	if busyTimeout != 5000 {
		t.Fatalf("read pool busy_timeout = %d，期望 5000", busyTimeout)
	}
	var journalMode string
	if err := db.Read(ctx).QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journalMode); err != nil {
		t.Fatalf("讀取 journal_mode: %v", err)
	}
	if !strings.EqualFold(journalMode, "wal") {
		t.Fatalf("journal_mode = %q，期望 wal", journalMode)
	}

	const writes = 50
	start := make(chan struct{})
	errs := make(chan error, writes)
	var wg sync.WaitGroup
	for i := 0; i < writes; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			errs <- db.Write(ctx, func(tx *sql.Tx) error {
				_, err := tx.ExecContext(ctx, `INSERT INTO test_items(value) VALUES(?)`, fmt.Sprintf("v-%02d", i))
				return err
			})
		}(i)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("並發寫入失敗: %v", err)
		}
	}

	if got := countItems(t, db, ""); got != writes {
		t.Fatalf("寫入筆數 = %d，期望 %d", got, writes)
	}
	assertMode0600(t, path)
	assertMode0600(t, path+"-wal")
	assertMode0600(t, path+"-shm")
}

func TestCancelledWriteNotAcknowledged(t *testing.T) {
	db, _ := openTestDB(t, store.Options{ReadConnections: 2, QueueSize: 4})
	ctx := context.Background()
	createItemsTable(t, db)

	t.Run("排隊中取消", func(t *testing.T) {
		started := make(chan struct{})
		release := make(chan struct{})
		blockerDone := make(chan error, 1)
		go func() {
			blockerDone <- db.Write(ctx, func(tx *sql.Tx) error {
				close(started)
				<-release
				_, err := tx.ExecContext(ctx, `INSERT INTO test_items(value) VALUES('blocker')`)
				return err
			})
		}()
		<-started

		queuedCtx, cancel := context.WithCancel(ctx)
		queuedDone := make(chan error, 1)
		go func() {
			queuedDone <- db.Write(queuedCtx, func(tx *sql.Tx) error {
				_, err := tx.ExecContext(ctx, `INSERT INTO test_items(value) VALUES('cancelled-queued')`)
				return err
			})
		}()
		time.Sleep(50 * time.Millisecond)
		cancel()

		select {
		case err := <-queuedDone:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("排隊取消錯誤 = %v，期望 context.Canceled", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("排隊中的寫入未隨 context 取消返回")
		}

		close(release)
		if err := <-blockerDone; err != nil {
			t.Fatalf("阻塞寫入失敗: %v", err)
		}
		if err := db.Write(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `INSERT INTO test_items(value) VALUES('after')`)
			return err
		}); err != nil {
			t.Fatalf("後續寫入失敗: %v", err)
		}
		if got := countItems(t, db, `value = ?`, "cancelled-queued"); got != 0 {
			t.Fatalf("已取消的排隊寫入被提交 %d 筆", got)
		}
	})

	t.Run("執行中取消", func(t *testing.T) {
		writeCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		err := db.Write(writeCtx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(writeCtx, `INSERT INTO test_items(value) VALUES('cancelled-running')`); err != nil {
				return err
			}
			cancel()
			return nil
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("執行中取消錯誤 = %v，期望 context.Canceled", err)
		}
		if got := countItems(t, db, `value = ?`, "cancelled-running"); got != 0 {
			t.Fatalf("執行中取消的寫入被提交 %d 筆", got)
		}
	})

	t.Run("呼叫前已取消", func(t *testing.T) {
		writeCtx, cancel := context.WithCancel(ctx)
		cancel()
		called := false
		err := db.Write(writeCtx, func(tx *sql.Tx) error {
			called = true
			return nil
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("呼叫前取消錯誤 = %v，期望 context.Canceled", err)
		}
		if called {
			t.Fatal("已取消的 context 仍執行 callback")
		}
	})
}

func TestMigrationsRepeatAndRejectChangedHash(t *testing.T) {
	db, _ := openTestDB(t, store.Options{ReadConnections: 2, QueueSize: 8})
	ctx := context.Background()
	if err := db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `CREATE TABLE test_order(seq INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL)`)
		return err
	}); err != nil {
		t.Fatalf("建立測試順序表: %v", err)
	}

	sessionSQL := []byte(`INSERT INTO test_order(name) VALUES('identity/002_sessions.sql');`)
	setBots := store.MigrationSet{
		Module: "bots",
		Layer:  1,
		FS: fstest.MapFS{
			"001_bots.sql": &fstest.MapFile{Data: []byte(`INSERT INTO test_order(name) VALUES('bots/001_bots.sql');`)},
		},
	}
	setIdentityA := store.MigrationSet{
		Module: "identity",
		Layer:  1,
		FS: fstest.MapFS{
			"001_users.sql": &fstest.MapFile{Data: []byte(`
				CREATE TABLE identity_users(id TEXT PRIMARY KEY);
				INSERT INTO test_order(name) VALUES('identity/001_users.sql');
			`)},
			"002_sessions.sql": &fstest.MapFile{Data: sessionSQL},
		},
	}
	setIdentityB := store.MigrationSet{
		Module: "identity",
		Layer:  1,
		FS: fstest.MapFS{
			"002_sessions.sql": &fstest.MapFile{Data: sessionSQL},
			"003_devices.sql":  &fstest.MapFile{Data: []byte(`INSERT INTO test_order(name) VALUES('identity/003_devices.sql');`)},
		},
	}
	setMessaging := store.MigrationSet{
		Module: "messaging",
		Layer:  2,
		FS: fstest.MapFS{
			"001_messages.sql": &fstest.MapFile{Data: []byte(`INSERT INTO test_order(name) VALUES('messaging/001_messages.sql');`)},
		},
	}

	sets := []store.MigrationSet{setMessaging, setIdentityB, setBots, setIdentityA}
	if err := db.Migrate(ctx, sets); err != nil {
		t.Fatalf("第一次 Migrate: %v", err)
	}

	rows, err := db.Read(ctx).QueryContext(ctx, `SELECT name FROM test_order ORDER BY seq`)
	if err != nil {
		t.Fatalf("查詢遷移順序: %v", err)
	}
	defer rows.Close()
	var gotOrder []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("讀取遷移順序: %v", err)
		}
		gotOrder = append(gotOrder, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("讀取遷移順序: %v", err)
	}
	wantOrder := []string{
		"bots/001_bots.sql",
		"identity/001_users.sql",
		"identity/002_sessions.sql",
		"identity/003_devices.sql",
		"messaging/001_messages.sql",
	}
	if strings.Join(gotOrder, ",") != strings.Join(wantOrder, ",") {
		t.Fatalf("遷移順序 = %v，期望 %v", gotOrder, wantOrder)
	}
	var migrationCount int
	if err := db.Read(ctx).QueryRowContext(ctx, `SELECT COUNT(*) FROM store_migrations`).Scan(&migrationCount); err != nil {
		t.Fatalf("查詢 store_migrations: %v", err)
	}
	if migrationCount != len(wantOrder) {
		t.Fatalf("store_migrations 筆數 = %d，期望 %d", migrationCount, len(wantOrder))
	}

	if err := db.Migrate(ctx, sets); err != nil {
		t.Fatalf("重跑 Migrate: %v", err)
	}
	if err := db.Read(ctx).QueryRowContext(ctx, `SELECT COUNT(*) FROM test_order`).Scan(&migrationCount); err != nil {
		t.Fatalf("重跑後查詢順序表: %v", err)
	}
	if migrationCount != len(wantOrder) {
		t.Fatalf("重跑後順序表筆數 = %d，期望 %d", migrationCount, len(wantOrder))
	}

	changed := store.MigrationSet{
		Module: "identity",
		Layer:  1,
		FS: fstest.MapFS{
			"001_users.sql": &fstest.MapFile{Data: []byte(`
				CREATE TABLE identity_users(id TEXT PRIMARY KEY);
				INSERT INTO test_order(name) VALUES('identity/001_users.sql(changed)');
			`)},
		},
	}
	err = db.Migrate(ctx, []store.MigrationSet{changed})
	if err == nil {
		t.Fatal("修改已套用遷移應回錯")
	}
	if !errors.Is(err, store.ErrMigrationChanged) {
		t.Fatalf("錯誤 = %v，期望 ErrMigrationChanged", err)
	}
	if !strings.Contains(err.Error(), "migration_changed") {
		t.Fatalf("錯誤 = %v，期望包含 migration_changed", err)
	}
	var afterChanged int
	if err := db.Read(ctx).QueryRowContext(ctx, `SELECT COUNT(*) FROM test_order`).Scan(&afterChanged); err != nil {
		t.Fatalf("查詢變更後順序表: %v", err)
	}
	if afterChanged != len(wantOrder) {
		t.Fatalf("變更後順序表筆數 = %d，期望不變（%d）", afterChanged, len(wantOrder))
	}
}

func TestQuickCheckFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db", "alca.sqlite")
	db, err := store.Open(path, store.Options{ReadConnections: 2, QueueSize: 4})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	ctx := context.Background()
	if err := db.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `CREATE TABLE big_items(id INTEGER PRIMARY KEY, payload TEXT NOT NULL)`); err != nil {
			return err
		}
		payload := strings.Repeat("x", 1000)
		for i := 0; i < 200; i++ {
			if _, err := tx.ExecContext(ctx, `INSERT INTO big_items(payload) VALUES(?)`, payload); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("準備損毀測試資料: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	healthy, err := store.Open(path, store.Options{ReadConnections: 1, QueueSize: 1})
	if err != nil {
		t.Fatalf("正常資料庫重新 Open: %v", err)
	}
	if err := healthy.Close(); err != nil {
		t.Fatalf("正常資料庫 Close: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("讀取資料庫檔: %v", err)
	}
	if len(data) < 8192 {
		t.Fatalf("資料庫檔太小（%d bytes），無法測試損毀", len(data))
	}
	for i := 4096; i < 5120 && i < len(data); i++ {
		data[i] = 0xff
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("寫入損毀資料庫: %v", err)
	}

	corruptDB, err := store.Open(path, store.Options{ReadConnections: 1, QueueSize: 1})
	if err == nil {
		_ = corruptDB.Close()
		t.Fatal("損毀資料庫應在 Open 時被 quick_check 拒絕")
	}
	if !strings.Contains(err.Error(), "quick_check") {
		t.Fatalf("錯誤 = %v，期望來自 quick_check", err)
	}
}

func TestCloseDrainsWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db", "alca.sqlite")
	db, err := store.Open(path, store.Options{ReadConnections: 2, QueueSize: 4})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	ctx := context.Background()
	createItemsTable(t, db)

	const queued = 8
	started := make(chan struct{})
	release := make(chan struct{})
	blockerErr := make(chan error, 1)
	go func() {
		blockerErr <- db.Write(ctx, func(tx *sql.Tx) error {
			close(started)
			<-release
			_, err := tx.ExecContext(ctx, `INSERT INTO test_items(value) VALUES('blocker')`)
			return err
		})
	}()
	<-started

	var wg sync.WaitGroup
	ready := make(chan struct{}, queued)
	writeErrs := make(chan error, queued)
	for i := 0; i < queued; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ready <- struct{}{}
			writeErrs <- db.Write(ctx, func(tx *sql.Tx) error {
				_, err := tx.ExecContext(ctx, `INSERT INTO test_items(value) VALUES(?)`, fmt.Sprintf("queued-%d", i))
				return err
			})
		}(i)
	}
	for i := 0; i < queued; i++ {
		<-ready
	}
	time.Sleep(100 * time.Millisecond)

	closeDone := make(chan error, 1)
	go func() { closeDone <- db.Close() }()
	select {
	case err := <-closeDone:
		t.Fatalf("Close 在進行中的寫入完成前返回: %v", err)
	case <-time.After(50 * time.Millisecond):
	}

	close(release)
	if err := <-blockerErr; err != nil {
		t.Fatalf("阻塞寫入失敗: %v", err)
	}
	select {
	case err := <-closeDone:
		if err != nil {
			t.Fatalf("Close: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close 未在時限內完成")
	}
	wg.Wait()
	close(writeErrs)
	for err := range writeErrs {
		if err != nil {
			t.Errorf("排隊寫入失敗: %v", err)
		}
	}

	if err := db.Write(ctx, func(tx *sql.Tx) error { return nil }); err == nil {
		t.Fatal("Close 後 Write 應明確回錯")
	} else if !errors.Is(err, store.ErrClosed) {
		t.Fatalf("Close 後 Write 錯誤 = %v，期望 ErrClosed", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("重複 Close 應為 nil: %v", err)
	}

	reopened, err := store.Open(path, store.Options{ReadConnections: 2, QueueSize: 4})
	if err != nil {
		t.Fatalf("重新 Open: %v", err)
	}
	defer reopened.Close()
	if got := countItems(t, reopened, ""); got != queued+1 {
		t.Fatalf("重新開啟後筆數 = %d，期望 %d", got, queued+1)
	}
}
