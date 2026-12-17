package sharing_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/domain/sharing"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/bus"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

const (
	requesterID = "usr_bob"
	ownerID     = "usr_alice"
	adminID     = "usr_admin"
	outiderID   = "usr_carol"
)

type fakeUsers struct {
	users map[string]protocol.User
}

func (f *fakeUsers) GetUser(_ context.Context, userID string) (protocol.User, error) {
	user, ok := f.users[userID]
	if !ok {
		return protocol.User{}, errors.New("user not found")
	}
	return user, nil
}

type fakeSourceRuns struct {
	mu      sync.Mutex
	allowed map[string]bool
	calls   []string
}

func (f *fakeSourceRuns) OwnsRun(_ context.Context, p protocol.Principal, runID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, p.UserID+":"+runID)
	if !f.allowed[runID] || p.UserID != requesterID {
		return errors.New("run not owned")
	}
	return nil
}

type eventRecorder struct {
	mu     sync.Mutex
	events []bus.Event
}

func (r *eventRecorder) handler(_ context.Context, event bus.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, event)
}

func (r *eventRecorder) count(eventType bus.EventType) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	count := 0
	for _, event := range r.events {
		if event.Type == eventType {
			count++
		}
	}
	return count
}

type fixture struct {
	dbPath    string
	ctx       context.Context
	cancel    context.CancelFunc
	db        *store.DB
	bus       *bus.Bus
	requests  *sharing.Requests
	users     *fakeUsers
	runs      *fakeSourceRuns
	publisher *bus.Client
	recorder  *eventRecorder
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	dbPath := filepath.Join(t.TempDir(), "db", "alca.sqlite")
	db, err := store.Open(dbPath, store.Options{})
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := db.Migrate(ctx, []store.MigrationSet{sharing.Migrations(), sharing.MigrationsGrants()}); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	events := bus.New()
	users := &fakeUsers{users: map[string]protocol.User{
		requesterID: {ID: requesterID, DisplayName: "提出者", State: "active"},
		ownerID:     {ID: ownerID, DisplayName: "擁有者", State: "active"},
		adminID:     {ID: adminID, State: "active", Role: "admin"},
		outiderID:   {ID: outiderID, State: "active"},
	}}
	runs := &fakeSourceRuns{allowed: map[string]bool{"run_owned": true}}
	recorder := &eventRecorder{}
	if _, err := events.For("gateway").Subscribe([]bus.EventType{bus.AccessRequested, bus.AccessResolved}, recorder.handler, bus.SubOptions{Capacity: 32}); err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	fx := &fixture{
		ctx: ctx, cancel: cancel, db: db, dbPath: dbPath, bus: events, users: users, runs: runs,
		requests:  sharing.NewRequests(db, users, runs, events.For("sharing")),
		publisher: events.For("gateway"),
		recorder:  recorder,
	}
	t.Cleanup(func() {
		cancel()
		_ = db.Close()
		_ = events.Close(context.Background())
	})
	return fx
}

func (f *fixture) principal(userID, role string) protocol.Principal {
	return protocol.Principal{UserID: userID, Role: role, Capabilities: []string{}}
}

func sampleSpec() protocol.RequestSpec {
	return protocol.RequestSpec{
		ClientID:    "client_1",
		OwnerUserID: ownerID,
		Description: "的需求說明",
		Reason:      "我要核對資料",
		Paths:       []string{"library/team/report.txt"},
	}
}

func requestEventCount(f *fixture, eventType bus.EventType) int {
	return f.recorder.count(eventType)
}

func waitForEvent(t *testing.T, f *fixture, eventType bus.EventType, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if requestEventCount(f, eventType) >= want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("事件 %s 數量=%d，期望至少 %d", eventType, requestEventCount(f, eventType), want)
}

func hasErrorCode(err error, code string) bool {
	var protocolErr *protocol.Error
	return errors.As(err, &protocolErr) && protocolErr.Code == code
}

func TestRequestRetryAndConflict(t *testing.T) {
	fx := newFixture(t)
	spec := sampleSpec()
	first, err := fx.requests.RequestFiles(fx.ctx, fx.principal(requesterID, "member"), spec)
	if err != nil {
		t.Fatalf("RequestFiles: %v", err)
	}
	retry, err := fx.requests.RequestFiles(fx.ctx, fx.principal(requesterID, "member"), spec)
	if err != nil {
		t.Fatalf("重送: %v", err)
	}
	if retry.ID != first.ID {
		t.Fatalf("重送 ID=%s，期望 %s", retry.ID, first.ID)
	}
	spec.Reason = "不同的用途"
	if _, err := fx.requests.RequestFiles(fx.ctx, fx.principal(requesterID, "member"), spec); !hasErrorCode(err, "conflict") {
		t.Fatalf("不同內容重送應為 conflict，實際 %v", err)
	}
	waitForEvent(t, fx, bus.AccessRequested, 1)
	var events int
	if err := fx.db.Read(fx.ctx).QueryRowContext(fx.ctx,
		`SELECT COUNT(*) FROM sharing_access_receipts WHERE request_id = ? AND kind = 'access.requested'`, first.ID,
	).Scan(&events); err != nil || events != 1 {
		t.Fatalf("requested 收據數=%d, err=%v", events, err)
	}
}

func TestOwnerProjectionHidesSourceRun(t *testing.T) {
	fx := newFixture(t)
	spec := sampleSpec()
	spec.SourceRunID = "run_owned"
	created, err := fx.requests.RequestFiles(fx.ctx, fx.principal(requesterID, "member"), spec)
	if err != nil {
		t.Fatalf("RequestFiles: %v", err)
	}
	if created.SourceRunID != "run_owned" {
		t.Fatalf("requester 投影 source_run_id=%q", created.SourceRunID)
	}
	ownerView, err := fx.requests.GetRequest(fx.ctx, fx.principal(ownerID, "member"), created.ID)
	if err != nil {
		t.Fatalf("GetRequest(owner): %v", err)
	}
	if ownerView.SourceRunID != "" {
		t.Fatalf("owner 投影不應有 source_run_id，實際 %q", ownerView.SourceRunID)
	}
	list, err := fx.requests.ListRequests(fx.ctx, fx.principal(ownerID, "member"))
	if err != nil {
		t.Fatalf("ListRequests(owner): %v", err)
	}
	for _, item := range list {
		if item.SourceRunID != "" {
			t.Fatalf("ListRequests(owner) 項目 %s 揭露 source_run_id=%q", item.ID, item.SourceRunID)
		}
	}
	requesterList, err := fx.requests.ListRequests(fx.ctx, fx.principal(requesterID, "member"))
	if err != nil {
		t.Fatalf("ListRequests(requester): %v", err)
	}
	if len(requesterList) != 1 || requesterList[0].SourceRunID != "run_owned" {
		t.Fatalf("requester 投影=%+v", requesterList)
	}
}

func TestRequestSourceRunOwned(t *testing.T) {
	fx := newFixture(t)
	spec := sampleSpec()
	spec.SourceRunID = "run_foreign"
	spec.ClientID = "client_foreign"
	if _, err := fx.requests.RequestFiles(fx.ctx, fx.principal(requesterID, "member"), spec); err == nil {
		t.Fatal("來源 run 不屬於本人應回錯")
	}
	spec.SourceRunID = "run_owned"
	if _, err := fx.requests.RequestFiles(fx.ctx, fx.principal(requesterID, "member"), spec); err != nil {
		t.Fatalf("本人 run 應可建立請求: %v", err)
	}
	spec.ClientID = "client_other"
	if _, err := fx.requests.RequestFiles(fx.ctx, fx.principal(outiderID, "member"), spec); err == nil {
		t.Fatal("來源 run 只能由本人檢查")
	}
	if len(fx.runs.calls) != 3 {
		t.Fatalf("OwnsRun 呼叫次數=%d，期望 3", len(fx.runs.calls))
	}
	if fx.runs.calls[0] != requesterID+":run_foreign" || fx.runs.calls[1] != requesterID+":run_owned" || fx.runs.calls[2] != outiderID+":run_owned" {
		t.Fatalf("OwnsRun 呼叫=%v", fx.runs.calls)
	}
}

func TestOnlyRequesterCanCancelPending(t *testing.T) {
	fx := newFixture(t)
	created, err := fx.requests.RequestFiles(fx.ctx, fx.principal(requesterID, "member"), sampleSpec())
	if err != nil {
		t.Fatalf("RequestFiles: %v", err)
	}
	if _, err := fx.requests.CancelRequest(fx.ctx, fx.principal(ownerID, "member"), created.ID); !hasErrorCode(err, "not_found") {
		t.Fatalf("owner 取消應回 not_found，實際 %v", err)
	}
	if _, err := fx.requests.CancelRequest(fx.ctx, fx.principal(adminID, "admin"), created.ID); !hasErrorCode(err, "not_found") {
		t.Fatalf("admin 取消應回 not_found，實際 %v", err)
	}
	cancelled, err := fx.requests.CancelRequest(fx.ctx, fx.principal(requesterID, "member"), created.ID)
	if err != nil {
		t.Fatalf("requester 取消: %v", err)
	}
	if cancelled.State != "cancelled" {
		t.Fatalf("取消後 state=%q", cancelled.State)
	}
	again, err := fx.requests.CancelRequest(fx.ctx, fx.principal(requesterID, "member"), created.ID)
	if err != nil || again.State != "cancelled" {
		t.Fatalf("重複取消应回原狀態，actual=%+v err=%v", again, err)
	}
	waitForEvent(t, fx, bus.AccessResolved, 1)
	var receipts int
	if err := fx.db.Read(fx.ctx).QueryRowContext(fx.ctx,
		`SELECT COUNT(*) FROM sharing_access_receipts WHERE request_id = ? AND kind = 'access.resolved'`, created.ID,
	).Scan(&receipts); err != nil || receipts != 1 {
		t.Fatalf("cancel 收據數=%d, err=%v", receipts, err)
	}
}

func TestM1AuthorizerRejectsAdminRead(t *testing.T) {
	fx := newFixture(t)
	for _, principal := range []protocol.Principal{
		fx.principal(ownerID, "member"),
		fx.principal(adminID, "admin"),
		fx.principal(outiderID, "member"),
	} {
		allowed, _ := fx.requests.CanRead(fx.ctx, principal, requesterID, "library/team/report.txt")
		if allowed {
			t.Fatalf("M1 不允許 %s 跨人讀取", principal.UserID)
		}
	}
	allowed, _ := fx.requests.CanRead(fx.ctx, fx.principal(requesterID, "member"), requesterID, "library/team/report.txt")
	if !allowed {
		t.Fatal("本人讀取應允許")
	}
}

func TestDeliveryProjectionAndReceiptCursor(t *testing.T) {
	fx := newFixture(t)
	created, err := fx.requests.RequestFiles(fx.ctx, fx.principal(requesterID, "member"), sampleSpec())
	if err != nil {
		t.Fatalf("RequestFiles: %v", err)
	}
	manifest := []protocol.FileHash{{Name: "report.txt", SHA256: strings.Repeat("a", 64), Size: 12}}
	filesJSON, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	published := time.Now().UTC().Format(time.RFC3339)
	err = fx.db.Write(fx.ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(fx.ctx, `INSERT INTO sharing_deliveries(id, request_id, from_user_id, to_user_id, files_json, published_at) VALUES(?, ?, ?, ?, ?, ?)`,
			"del_1", created.ID, ownerID, requesterID, string(filesJSON), published); err != nil {
			return err
		}
		_, err := tx.ExecContext(fx.ctx, `UPDATE sharing_access_requests SET state = 'approved', decided_at = ?, delivery_id = ? WHERE id = ?`,
			published, "del_1", created.ID)
		return err
	})
	if err != nil {
		t.Fatalf("模擬核准: %v", err)
	}
	view, err := fx.requests.GetRequest(fx.ctx, fx.principal(requesterID, "member"), created.ID)
	if err != nil {
		t.Fatalf("GetRequest: %v", err)
	}
	if view.Delivery == nil || view.Delivery.ID != "del_1" || len(view.Delivery.Files) != 1 || view.Delivery.Files[0].Name != "report.txt" {
		t.Fatalf("delivery 投影=%+v", view.Delivery)
	}
	receipts, err := fx.requests.Receipts(fx.ctx, "", 10)
	if err != nil || len(receipts) != 1 {
		t.Fatalf("Receipts=%+v, err=%v", receipts, err)
	}
	if receipts[0].Action != "access.requested" || receipts[0].TargetUserID != ownerID {
		t.Fatalf("收據=%+v", receipts[0])
	}
	more, err := fx.requests.Receipts(fx.ctx, receipts[0].ID, 10)
	if err != nil || len(more) != 0 {
		t.Fatalf("cursor 後應為空，actual=%+v err=%v", more, err)
	}
}

func TestAccessRequestIncludesParticipantNames(t *testing.T) {
	fx := newFixture(t)
	created, err := fx.requests.RequestFiles(fx.ctx, fx.principal(requesterID, "member"), sampleSpec())
	if err != nil {
		t.Fatalf("RequestFiles: %v", err)
	}
	if created.RequesterName != "提出者" || created.OwnerName != "擁有者" {
		t.Fatalf("建立回應名稱=%q/%q", created.RequesterName, created.OwnerName)
	}
	for _, p := range []protocol.Principal{fx.principal(requesterID, "member"), fx.principal(ownerID, "member")} {
		view, err := fx.requests.GetRequest(fx.ctx, p, created.ID)
		if err != nil {
			t.Fatalf("GetRequest(%s): %v", p.UserID, err)
		}
		if view.RequesterName != "提出者" || view.OwnerName != "擁有者" {
			t.Fatalf("GetRequest(%s) 名稱=%q/%q", p.UserID, view.RequesterName, view.OwnerName)
		}
	}
	list, err := fx.requests.ListRequests(fx.ctx, fx.principal(requesterID, "member"))
	if err != nil || len(list) != 1 || list[0].RequesterName != "提出者" || list[0].OwnerName != "擁有者" {
		t.Fatalf("ListRequests=%+v, err=%v", list, err)
	}
	if _, err := fx.requests.GetRequest(fx.ctx, fx.principal(outiderID, "member"), created.ID); err == nil {
		t.Fatal("無關成員不得讀取請求，包含雙方名稱")
	}
}
