package audit_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/audit"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
	_ "modernc.org/sqlite"
)

type testWriter struct {
	db *store.DB
}

func (w testWriter) Write(ctx context.Context, fn func(*sql.Tx) error) error {
	return w.db.Write(ctx, fn)
}

func (w testWriter) Read(context.Context) *sql.DB {
	return w.db.Read(context.Background())
}

type testPublisher struct {
	mu      sync.Mutex
	entries []protocol.Receipt
	err     error
}

func (p *testPublisher) Appended(_ context.Context, _ int64, receipt protocol.Receipt) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.err != nil {
		return p.err
	}
	p.entries = append(p.entries, receipt)
	return nil
}

func (p *testPublisher) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.entries)
}

func newTestLog(t *testing.T, pub audit.Publisher) (*audit.Log, *store.DB) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "audit.db"), store.Options{})
	if err != nil {
		t.Fatalf("開啟資料庫: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(context.Background(), []store.MigrationSet{{
		Module: "audit",
		Layer:  0,
		FS:     audit.Schema(),
	}}); err != nil {
		t.Fatalf("執行遷移: %v", err)
	}
	return audit.New(testWriter{db: db}, pub), db
}

func testReceipt(id, target string) protocol.Receipt {
	return protocol.Receipt{
		ID:           id,
		ActorKind:    "user",
		ActorUserID:  "u-actor",
		ActorBotID:   "",
		TargetUserID: target,
		Action:       "access.granted",
		TargetRef:    "request-1",
		TS:           time.Date(2026, 12, 17, 1, 2, 3, 0, time.UTC),
		DetailJSON:   json.RawMessage(`{"z":1,"a":{"b":2}}`),
	}
}

func TestSchema(t *testing.T) {
	entries, err := fs.ReadDir(audit.Schema(), "schema")
	if err != nil || len(entries) != 1 || entries[0].Name() != "001_audit.sql" {
		t.Fatalf("Schema 內容 = %v, %v", entries, err)
	}
}

func TestReceiptImportIdempotent(t *testing.T) {
	pub := &testPublisher{}
	logDB, _ := newTestLog(t, pub)
	ctx := context.Background()
	receipt := testReceipt("rcpt-1", "u-target")
	for i := 0; i < 2; i++ {
		if err := logDB.Append(ctx, receipt); err != nil {
			t.Fatalf("第 %d 次 Append: %v", i+1, err)
		}
	}
	if pub.count() != 2 {
		t.Fatalf("事件次數 = %d，期望每次提交後通知", pub.count())
	}
	ok, count, err := logDB.Verify(ctx)
	if err != nil || !ok || count != 1 {
		t.Fatalf("Verify = %v, %d, %v", ok, count, err)
	}
	receipt.Action = "changed"
	if err := logDB.Append(ctx, receipt); err != nil {
		t.Fatalf("重複 Append: %v", err)
	}
	items, _, err := logDB.ListByTarget(ctx, "u-target", 0, 10)
	if err != nil || len(items) != 1 || items[0].Action != "access.granted" {
		t.Fatalf("ListByTarget = %+v, %v", items, err)
	}
}

func TestVerifyDetectsTamperedRow(t *testing.T) {
	logDB, db := newTestLog(t, nil)
	ctx := context.Background()
	for i := 1; i <= 3; i++ {
		if err := logDB.Append(ctx, testReceipt(fmt.Sprintf("rcpt-%d", i), "u-target")); err != nil {
			t.Fatalf("Append: %v", err)
		}
	}
	if ok, count, err := logDB.Verify(ctx); err != nil || !ok || count != 3 {
		t.Fatalf("竄改前 Verify = %v, %d, %v", ok, count, err)
	}
	if err := db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE audit_log SET action = 'tampered' WHERE id = 2`)
		return err
	}); err != nil {
		t.Fatalf("竄改紀錄: %v", err)
	}
	if ok, count, err := logDB.Verify(ctx); err != nil || ok || count != 2 {
		t.Fatalf("竄改後 Verify = %v, %d, %v", ok, count, err)
	}
}

func TestTargetPaginationIsolated(t *testing.T) {
	logDB, _ := newTestLog(t, nil)
	ctx := context.Background()
	for i, target := range []string{"u-a", "u-b", "u-a", "u-a"} {
		receipt := testReceipt(fmt.Sprintf("rcpt-%d", i), target)
		receipt.TS = receipt.TS.Add(time.Duration(i) * time.Second)
		if err := logDB.Append(ctx, receipt); err != nil {
			t.Fatalf("Append: %v", err)
		}
	}
	items, cursor, err := logDB.ListByTarget(ctx, "u-a", 0, 2)
	if err != nil || len(items) != 2 || cursor != 3 {
		t.Fatalf("第一頁 = %d 筆, cursor=%d, err=%v", len(items), cursor, err)
	}
	items, next, err := logDB.ListByTarget(ctx, "u-a", cursor, 10)
	if err != nil || len(items) != 1 || next <= cursor {
		t.Fatalf("第二頁 = %d 筆, cursor=%d, err=%v", len(items), next, err)
	}
	other, _, err := logDB.ListByTarget(ctx, "u-b", 0, 10)
	if err != nil || len(other) != 1 || other[0].TargetUserID != "u-b" {
		t.Fatalf("u-b 紀錄 = %+v, %v", other, err)
	}
	if items, _, err := logDB.ListByTarget(ctx, "u-missing", 0, 10); err != nil || len(items) != 0 {
		t.Fatalf("不存在 target = %+v, %v", items, err)
	}
}

func TestConcurrentAppendChain(t *testing.T) {
	pub := &testPublisher{}
	logDB, _ := newTestLog(t, pub)
	const total = 40
	var wg sync.WaitGroup
	errCh := make(chan error, total)
	for i := 0; i < total; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			receipt := testReceipt(fmt.Sprintf("rcpt-%02d", i), "u-target")
			receipt.TS = receipt.TS.Add(time.Duration(i) * time.Millisecond)
			if err := logDB.Append(context.Background(), receipt); err != nil {
				errCh <- err
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Errorf("併發 Append: %v", err)
	}
	if ok, count, err := logDB.Verify(context.Background()); err != nil || !ok || count != total {
		t.Fatalf("Verify = %v, %d, %v", ok, count, err)
	}
	if pub.count() != total {
		t.Fatalf("事件次數 = %d，期望 %d", pub.count(), total)
	}
}

func TestAppendPublishErrorDoesNotRollback(t *testing.T) {
	pub := &testPublisher{err: errors.New("事件錯誤")}
	logDB, _ := newTestLog(t, pub)
	if err := logDB.Append(context.Background(), testReceipt("rcpt-1", "u-target")); !errors.Is(err, pub.err) {
		t.Fatalf("Append 錯誤 = %v", err)
	}
	if ok, count, err := logDB.Verify(context.Background()); err != nil || !ok || count != 1 {
		t.Fatalf("Verify = %v, %d, %v", ok, count, err)
	}
}
