package sharing_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/domain/files"
	"github.com/ihsieh31/alca-bots/server/internal/domain/sharing"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/bus"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

type recoveryDelivery struct {
	*fakeDelivery
	staged []files.StagedDelivery
}

func (d *recoveryDelivery) Staged(context.Context) ([]files.StagedDelivery, error) {
	return append([]files.StagedDelivery(nil), d.staged...), nil
}

type fakeAudit struct {
	mu       sync.Mutex
	appended []string
	failOn   map[string]bool
}

func (a *fakeAudit) Append(_ context.Context, receipt protocol.Receipt) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.failOn[receipt.ID] {
		return errors.New("audit: 測試要求暫時失敗")
	}
	a.appended = append(a.appended, receipt.ID)
	return nil
}

func (a *fakeAudit) ids() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.appended...)
}

type recoveryFixture struct {
	*decisionFixture
	delivery *recoveryDelivery
	log      *fakeAudit
	recovery *sharing.Recovery
}

func newRecoveryFixture(t *testing.T) *recoveryFixture {
	t.Helper()
	base := newDecisionFixture(t)
	delivery := &recoveryDelivery{fakeDelivery: base.delivery}
	log := &fakeAudit{failOn: map[string]bool{}}
	recovery := sharing.NewRecovery(base.db, base.requests, delivery, log, base.bus.For("sharing"))
	return &recoveryFixture{decisionFixture: base, delivery: delivery, log: log, recovery: recovery}
}

func (f *recoveryFixture) publishCounts() []string {
	f.delivery.mu.Lock()
	defer f.delivery.mu.Unlock()
	return append([]string(nil), f.delivery.published...)
}

func (f *recoveryFixture) discardCounts() []string {
	f.delivery.mu.Lock()
	defer f.delivery.mu.Unlock()
	return append([]string(nil), f.delivery.discarded...)
}

func seedApprovedUnpublished(t *testing.T, fx *recoveryFixture) {
	t.Helper()
	id, err := protocol.NewID("del")
	if err != nil {
		t.Fatalf("NewID: %v", err)
	}
	manifest, err := json.Marshal([]protocol.FileHash{{Name: "report.txt", SHA256: decisionHash, Size: 12}})
	if err != nil {
		t.Fatalf("Marshal manifest: %v", err)
	}
	err = fx.db.Write(fx.ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(fx.ctx, `INSERT INTO sharing_deliveries(
			id, request_id, from_user_id, to_user_id, files_json, published_at
		) VALUES(?, ?, ?, ?, ?, NULL)`, id, fx.request.ID, decisionOwner, decisionUser, string(manifest)); err != nil {
			return err
		}
		_, err := tx.ExecContext(fx.ctx,
			`UPDATE sharing_access_requests SET state = 'approved', decided_at = ? WHERE id = ?`,
			time.Now().UTC().Format(time.RFC3339), fx.request.ID)
		return err
	})
	if err != nil {
		t.Fatalf("準備核准未公開資料: %v", err)
	}
	fx.request.State = "approved"
	fx.request.DeliveryID = id
}

func seedTerminalRequest(t *testing.T, fx *recoveryFixture, state, requestID, toUser string) {
	t.Helper()
	spec := sampleSpec()
	spec.ClientID = requestID
	err := fx.db.Write(fx.ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(fx.ctx, `INSERT INTO sharing_access_requests(
			id, client_id, requester_user_id, owner_user_id, description, paths_json, reason,
			state, created_at, expires_at, request_hash
		) VALUES(?, ?, ?, ?, ?, '[]', ?, ?, ?, ?, ?)`,
			requestID, "client_"+requestID, toUser, decisionOwner, spec.Description, spec.Reason, state,
			time.Now().UTC().Format(time.RFC3339),
			time.Now().UTC().Add(7*24*time.Hour).Format(time.RFC3339), "hash-"+requestID)
		return err
	})
	if err != nil {
		t.Fatalf("準備終態請求: %v", err)
	}
}

func readPublished(t *testing.T, fx *recoveryFixture, requestID string) string {
	t.Helper()
	var value string
	err := fx.db.Read(fx.ctx).QueryRowContext(fx.ctx,
		`SELECT COALESCE(published_at, '') FROM sharing_deliveries WHERE request_id = ?`, requestID).Scan(&value)
	if err != nil {
		t.Fatalf("讀取 published_at: %v", err)
	}
	return value
}

func TestRecoverApprovedBeforePublished(t *testing.T) {
	fx := newRecoveryFixture(t)
	seedApprovedUnpublished(t, fx)

	if err := fx.recovery.Recover(fx.ctx); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if got := fx.publishCounts(); len(got) != 1 || got[0] != decisionUser+":"+fx.request.ID {
		t.Fatalf("Publish 呼叫=%v", got)
	}
	if readPublished(t, fx, fx.request.ID) == "" {
		t.Fatal("Recover 後應補上 published_at")
	}
	waitForEvent(t, fx.fixture, bus.AccessResolved, 1)
}

func TestRecoverRenameBeforeFlag(t *testing.T) {
	fx := newRecoveryFixture(t)
	seedApprovedUnpublished(t, fx)
	fx.delivery.publishErr = errors.New("回覆失聯")
	_ = fx.recovery.Recover(fx.ctx)
	fx.delivery.mu.Lock()
	fx.delivery.publishErr = nil
	fx.delivery.mu.Unlock()
	if err := fx.db.Write(fx.ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(fx.ctx,
			`UPDATE sharing_deliveries SET published_at = NULL WHERE request_id = ?`, fx.request.ID)
		return err
	}); err != nil {
		t.Fatalf("模擬標記失聯: %v", err)
	}
	if err := fx.recovery.Tick(fx.ctx); err != nil {
		t.Fatalf("Tick 重做: %v", err)
	}
	if len(fx.publishCounts()) != 2 {
		t.Fatalf("Publish 呼叫次數=%d，期望重做一次", len(fx.publishCounts()))
	}
	if readPublished(t, fx, fx.request.ID) == "" {
		t.Fatal("重做後應補上 published_at")
	}
	waitForEvent(t, fx.fixture, bus.AccessResolved, 1)
}
func TestDiscardUnapprovedStageAfterRestart(t *testing.T) {
	fx := newRecoveryFixture(t)
	deniedID := "req_denied_recovery"
	cancelledID := "req_cancelled_recovery"
	seedTerminalRequest(t, fx, "denied", deniedID, decisionUser)
	seedTerminalRequest(t, fx, "cancelled", cancelledID, decisionUser)
	fx.delivery.staged = []files.StagedDelivery{
		{RequestID: deniedID, FromUserID: decisionOwner, ToUserID: decisionUser},
		{RequestID: cancelledID, FromUserID: decisionOwner, ToUserID: decisionUser},
	}

	if err := fx.recovery.Recover(fx.ctx); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	discarded := fx.discardCounts()
	if len(discarded) != 2 {
		t.Fatalf("Discard 呼叫=%v，期望只清理已終態且未核准的暫存", discarded)
	}
	for _, want := range []string{decisionUser + ":" + deniedID, decisionUser + ":" + cancelledID} {
		found := false
		for _, got := range discarded {
			if got == want {
				found = true
			}
		}
		if !found {
			t.Fatalf("Discard 缺少 %s，實際 %v", want, discarded)
		}
	}
}

func TestExpireRacesDecision(t *testing.T) {
	fx := newRecoveryFixture(t)
	spec := sampleSpec()
	spec.ClientID = "client_expire_race"
	created, err := fx.requests.RequestFiles(fx.ctx, fx.principal(decisionUser, "member"), spec)
	if err != nil {
		t.Fatalf("RequestFiles: %v", err)
	}
	err = fx.db.Write(fx.ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(fx.ctx,
			`UPDATE sharing_access_requests SET expires_at = ? WHERE id = ?`,
			time.Now().UTC().Add(-time.Hour).Format(time.RFC3339), created.ID)
		return err
	})
	if err != nil {
		t.Fatalf("設定逾期時間: %v", err)
	}

	var wg sync.WaitGroup
	wg.Add(2)
	var decideErr, tickErr error
	go func() {
		defer wg.Done()
		_, decideErr = fx.decisions.DecideRequest(fx.ctx, fx.principal(decisionOwner, "member"), created.ID, decisionSpec())
	}()
	go func() {
		defer wg.Done()
		tickErr = fx.recovery.Tick(fx.ctx)
	}()
	wg.Wait()
	if tickErr != nil {
		t.Fatalf("Tick: %v", tickErr)
	}

	var state string
	if err := fx.db.Read(fx.ctx).QueryRowContext(fx.ctx,
		`SELECT state FROM sharing_access_requests WHERE id = ?`, created.ID).Scan(&state); err != nil {
		t.Fatalf("讀取狀態: %v", err)
	}
	if state == "approved" && decideErr != nil {
		t.Fatalf("核准勝出卻回錯: %v", decideErr)
	}
	if state == "expired" && decideErr == nil {
		t.Fatal("逾期勝出時核准應回 conflict")
	}
	if state != "approved" && state != "expired" {
		t.Fatalf("狀態=%s", state)
	}
	waitForEvent(t, fx.fixture, bus.AccessResolved, 1)
}

func TestAuditRetryAllReceiptsVerify(t *testing.T) {
	fx := newRecoveryFixture(t)
	spec := sampleSpec()
	_, err := fx.requests.RequestFiles(fx.ctx, fx.principal(decisionUser, "member"), spec)
	if err != nil {
		t.Fatalf("RequestFiles: %v", err)
	}
	receipts, err := fx.requests.Receipts(fx.ctx, "", 1)
	if err != nil || len(receipts) != 1 {
		t.Fatalf("Receipts 第一頁=%d, %v", len(receipts), err)
	}
	fx.log.failOn[receipts[0].ID] = true
	if err := fx.recovery.Tick(fx.ctx); err == nil {
		t.Fatal("首頁匯入失敗時 Tick 應回錯")
	}
	delete(fx.log.failOn, receipts[0].ID)
	if err := fx.recovery.Tick(fx.ctx); err != nil {
		t.Fatalf("重試全部收據: %v", err)
	}
	ids := fx.log.ids()
	if len(ids) < 1 || ids[0] != receipts[0].ID {
		t.Fatalf("audit 收到的收據=%v", ids)
	}
	if err := fx.recovery.Tick(fx.ctx); err != nil {
		t.Fatalf("再次補查: %v", err)
	}
	unique := map[string]bool{}
	for _, id := range fx.log.ids() {
		unique[id] = true
	}
	if len(unique) != len(receipts) {
		t.Fatalf("audit 去重失敗，唯一收據=%d，全部=%d", len(unique), len(fx.log.ids()))
	}
}

func TestRecoveryUsesStableReceiptCursor(t *testing.T) {
	db, err := store.Open(t.TempDir()+"/alca.sqlite", store.Options{})
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx := context.Background()
	if err := db.Migrate(ctx, []store.MigrationSet{sharing.Migrations()}); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	const count = 7
	reqID := "req_cursor"
	err = db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO sharing_access_requests(
			id, client_id, requester_user_id, owner_user_id, description, paths_json, reason,
			state, created_at, expires_at, request_hash
		) VALUES(?, 'client_cursor', 'usr_bob', 'usr_alice', 'cursor', '[]', 'cursor', 'pending', ?, ?, 'cursor')`,
			reqID, time.Now().UTC().Format(time.RFC3339),
			time.Now().UTC().Add(time.Hour).Format(time.RFC3339))
		return err
	})
	if err != nil {
		t.Fatalf("插入請求: %v", err)
	}
	ids := make([]string, 0, count)
	for index := 0; index < count; index++ {
		id := fmt.Sprintf("rcpt_cursor_%02d", index)
		ids = append(ids, id)
		payload, err := json.Marshal(protocol.Receipt{ID: id})
		if err != nil {
			t.Fatalf("Marshal receipt: %v", err)
		}
		err = db.Write(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `INSERT INTO sharing_access_receipts(
				id, request_id, kind, actor_user_id, target_user_id, ts, payload_json
			) VALUES(?, ?, 'access.resolved', 'usr_a', 'usr_b', ?, ?)`,
				id, reqID, time.Now().UTC().Format(time.RFC3339), string(payload))
			return err
		})
		if err != nil {
			t.Fatalf("插入收據: %v", err)
		}
	}

	after := int64(0)
	seen := []string{}
	for page := 0; page < count+1; page++ {
		rows, err := db.Read(ctx).QueryContext(ctx,
			`SELECT payload_json FROM sharing_access_receipts WHERE rowid > ? ORDER BY rowid ASC LIMIT 2`, after)
		if err != nil {
			t.Fatalf("查詢分頁: %v", err)
		}
		pageIDs := []string{}
		for rows.Next() {
			var raw []byte
			if err := rows.Scan(&raw); err != nil {
				t.Fatalf("Scan receipt: %v", err)
			}
			var receipt protocol.Receipt
			if err := json.Unmarshal(raw, &receipt); err != nil {
				t.Fatalf("Unmarshal receipt: %v", err)
			}
			pageIDs = append(pageIDs, receipt.ID)
		}
		if err := rows.Close(); err != nil {
			t.Fatalf("Close rows: %v", err)
		}
		if len(pageIDs) == 0 {
			break
		}
		seen = append(seen, pageIDs...)
		lastID := pageIDs[len(pageIDs)-1]
		if err := db.Read(ctx).QueryRowContext(ctx,
			`SELECT rowid FROM sharing_access_receipts WHERE id = ?`, lastID).Scan(&after); err != nil {
			t.Fatalf("讀取收據游標: %v", err)
		}
	}

	if len(seen) != count {
		t.Fatalf("分頁收據數=%d，期望 %d", len(seen), count)
	}
	for index := range ids {
		if seen[index] != ids[index] {
			t.Fatalf("第 %d 筆=%s，期望 %s", index, seen[index], ids[index])
		}
	}
}
