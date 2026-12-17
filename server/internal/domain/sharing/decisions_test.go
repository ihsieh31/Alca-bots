package sharing_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/ihsieh31/alca-bots/server/internal/domain/files"
	"github.com/ihsieh31/alca-bots/server/internal/domain/sharing"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/bus"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

const (
	decisionClientKey = "client_decide_1"
	decisionHash      = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	decisionUser      = "usr_bob"
	decisionOwner     = "usr_alice"
	decisionAdmin     = "usr_admin"
)

type decisionFixture struct {
	*fixture
	decisions *sharing.Decisions
	delivery  *fakeDelivery
	request   protocol.AccessRequest
}

func newDecisionFixture(t *testing.T) *decisionFixture {
	t.Helper()
	base := newFixture(t)
	delivery := &fakeDelivery{
		hashes: []protocol.FileHash{{Name: "report.txt", SHA256: decisionHash, Size: 12}},
	}
	decisions := sharing.NewDecisions(base.db, base.requests, delivery, base.bus.For("sharing"))
	request, err := base.requests.RequestFiles(base.ctx, base.principal(decisionUser, "member"), sampleSpec())
	if err != nil {
		t.Fatalf("RequestFiles: %v", err)
	}
	return &decisionFixture{fixture: base, decisions: decisions, delivery: delivery, request: request}
}

func decisionSpec() protocol.Decision {
	return protocol.Decision{
		ClientID:  decisionClientKey,
		Mode:      "once",
		Approve:   true,
		Selection: []string{"library/team/report.txt"},
	}
}

func readCounter(t *testing.T, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var count int
	if err := db.QueryRow(query, args...).Scan(&count); err != nil {
		t.Fatalf("read counter: %v", err)
	}
	return count
}

func readDecisionState(t *testing.T, fx *decisionFixture) string {
	t.Helper()
	var state string
	if err := fx.db.Read(fx.ctx).QueryRowContext(fx.ctx,
		`SELECT state FROM sharing_access_requests WHERE id = ?`, fx.request.ID).Scan(&state); err != nil {
		t.Fatalf("read state: %v", err)
	}
	return state
}

func readPublishedAt(t *testing.T, fx *decisionFixture) string {
	t.Helper()
	var publishedAt string
	if err := fx.db.Read(fx.ctx).QueryRowContext(fx.ctx,
		`SELECT COALESCE(published_at, '') FROM sharing_deliveries WHERE request_id = ?`, fx.request.ID).Scan(&publishedAt); err != nil {
		t.Fatalf("read published_at: %v", err)
	}
	return publishedAt
}

func countReceipts(t *testing.T, fx *decisionFixture, kind string) int {
	t.Helper()
	return readCounter(t, fx.db.Read(fx.ctx),
		`SELECT COUNT(*) FROM sharing_access_receipts WHERE request_id = ? AND kind = ?`, fx.request.ID, kind)
}

type readCloser struct {
	io.Reader
	closed bool
}

func (r *readCloser) Close() error {
	r.closed = true
	return nil
}

type stageCall struct {
	fromUser  string
	toUser    string
	requestID string
	paths     []string
}

type fakeDelivery struct {
	mu             sync.Mutex
	hashes         []protocol.FileHash
	stages         []stageCall
	published      []string
	discarded      []string
	opens          []string
	openErr        error
	stageErr       error
	publishErr     error
	stageAfter     func()
	stageCommitted func() bool
	publishBefore  func()
}

func (f *fakeDelivery) StageDelivery(_ context.Context, fromUser, toUser, requestID string, paths []string) ([]protocol.FileHash, error) {
	f.mu.Lock()
	f.stages = append(f.stages, stageCall{fromUser, toUser, requestID, append([]string(nil), paths...)})
	after, committed := f.stageAfter, f.stageCommitted
	stageErr, hashes := f.stageErr, append([]protocol.FileHash(nil), f.hashes...)
	f.mu.Unlock()
	if after != nil {
		after()
	}
	if committed != nil && !committed() {
		return hashes, errors.New("sharing: 測試要求核准尚未提交")
	}
	if stageErr != nil {
		return nil, stageErr
	}
	return hashes, nil
}

func (f *fakeDelivery) PublishDelivery(_ context.Context, toUser, requestID string) error {
	f.mu.Lock()
	f.published = append(f.published, toUser+":"+requestID)
	before := f.publishBefore
	err := f.publishErr
	f.mu.Unlock()
	if before != nil {
		before()
	}
	return err
}

func (f *fakeDelivery) DiscardDelivery(_ context.Context, toUser, requestID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.discarded = append(f.discarded, toUser+":"+requestID)
	return nil
}

func (f *fakeDelivery) OpenDelivery(_ context.Context, toUser, requestID, name, wantSHA256 string) (io.ReadCloser, error) {
	f.mu.Lock()
	f.opens = append(f.opens, toUser+":"+requestID+":"+name+":"+wantSHA256)
	err := f.openErr
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return &readCloser{Reader: strings.NewReader("test content")}, nil
}

func (f *fakeDelivery) Staged(context.Context) ([]files.StagedDelivery, error) {
	return nil, nil
}

func (f *fakeDelivery) callCount(field string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch field {
	case "stage":
		return len(f.stages)
	case "publish":
		return len(f.published)
	case "open":
		return len(f.opens)
	default:
		return 0
	}
}

func TestApproveStageBeforeOwnCommitPublishAfter(t *testing.T) {
	fx := newDecisionFixture(t)
	fx.delivery.stageCommitted = func() bool {
		var state string
		if err := fx.db.Read(fx.ctx).QueryRowContext(fx.ctx,
			`SELECT state FROM sharing_access_requests WHERE id = ?`, fx.request.ID).Scan(&state); err != nil {
			return false
		}
		return state == "pending"
	}
	fx.delivery.publishBefore = func() {
		if state := readDecisionState(t, fx); state != "approved" {
			t.Fatalf("Publish 前狀態=%s，期望 approved", state)
		}
		if readPublishedAt(t, fx) != "" {
			t.Fatal("Publish 前不應有 published_at")
		}
		if countReceipts(t, fx, "access.resolved") != 1 {
			t.Fatal("Publish 前 access.resolved 收據應已提交")
		}
	}

	approved, err := fx.decisions.DecideRequest(fx.ctx, fx.principal(decisionOwner, "member"), fx.request.ID, decisionSpec())
	if err != nil {
		t.Fatalf("DecideRequest: %v", err)
	}
	if approved.State != "approved" || approved.DeliveryID == "" || approved.Delivery == nil {
		t.Fatalf("核准結果=%+v", approved)
	}
	if readPublishedAt(t, fx) == "" {
		t.Fatal("Publish 後應補上 published_at")
	}
	if countReceipts(t, fx, "access.resolved") != 1 {
		t.Fatal("核准收據數不為 1")
	}
	if fx.delivery.callCount("stage") != 1 || fx.delivery.callCount("publish") != 1 {
		t.Fatalf("stage=%d publish=%d", fx.delivery.callCount("stage"), fx.delivery.callCount("publish"))
	}
	waitForEvent(t, fx.fixture, bus.AccessResolved, 1)
}

func TestDecideRetryConflict(t *testing.T) {
	fx := newDecisionFixture(t)
	owner := fx.principal(decisionOwner, "member")
	decision := decisionSpec()
	first, err := fx.decisions.DecideRequest(fx.ctx, owner, fx.request.ID, decision)
	if err != nil {
		t.Fatalf("DecideRequest: %v", err)
	}
	retry, err := fx.decisions.DecideRequest(fx.ctx, owner, fx.request.ID, decision)
	if err != nil {
		t.Fatalf("相同決定重送: %v", err)
	}
	if retry.ID != first.ID || retry.State != first.State || retry.DeliveryID != first.DeliveryID {
		t.Fatalf("重送結果=%+v，原結果=%+v", retry, first)
	}
	decision.Selection = []string{"library/team/other.txt"}
	if _, err := fx.decisions.DecideRequest(fx.ctx, owner, fx.request.ID, decision); !hasErrorCode(err, "conflict") {
		t.Fatalf("同 key 不同 selection 應 conflict，實際 %v", err)
	}
	decision = decisionSpec()
	decision.Approve = false
	decision.Selection = nil
	if _, err := fx.decisions.DecideRequest(fx.ctx, owner, fx.request.ID, decision); !hasErrorCode(err, "conflict") {
		t.Fatalf("終態改拒絕應 conflict，實際 %v", err)
	}
	if _, err := fx.decisions.DecideRequest(fx.ctx, fx.principal(decisionUser, "member"), fx.request.ID, decisionSpec()); !hasErrorCode(err, "not_found") {
		t.Fatalf("非 owner 決定應 not_found，實際 %v", err)
	}
	if fx.delivery.callCount("stage") != 1 || fx.delivery.callCount("publish") != 1 {
		t.Fatal("重送與衝突不得重新 stage 或 publish")
	}
}

func TestCancelAfterApproveReturnsConflict(t *testing.T) {
	fx := newDecisionFixture(t)
	owner := fx.principal(decisionOwner, "member")
	requester := fx.principal(decisionUser, "member")
	if _, err := fx.decisions.DecideRequest(fx.ctx, owner, fx.request.ID, decisionSpec()); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.requests.CancelRequest(fx.ctx, requester, fx.request.ID); !hasErrorCode(err, "conflict") {
		t.Fatalf("已核准的請求不能回報撤回成功: %v", err)
	}
	if readDecisionState(t, fx) != "approved" || countReceipts(t, fx, "access.resolved") != 1 {
		t.Fatal("撤回衝突不得改變終態或增加收據")
	}
}

func TestRepeatDeniedDecisionReturnsSameTerminal(t *testing.T) {
	fx := newDecisionFixture(t)
	owner := fx.principal(decisionOwner, "member")
	decision := decisionSpec()
	decision.Approve = false
	decision.Selection = nil
	for range 2 {
		result, err := fx.decisions.DecideRequest(fx.ctx, owner, fx.request.ID, decision)
		if err != nil || result.State != "denied" {
			t.Fatalf("拒絕重送應得到相同終態：%+v, %v", result, err)
		}
	}
	if fx.delivery.callCount("stage") != 0 || countReceipts(t, fx, "access.resolved") != 1 {
		t.Fatal("拒絕重送不得建立檔案或重複收據")
	}
}

func TestCancelApproveRaceOneTerminal(t *testing.T) {
	fx := newDecisionFixture(t)
	owner := fx.principal(decisionOwner, "member")
	requester := fx.principal(decisionUser, "member")
	decision := decisionSpec()

	var wg sync.WaitGroup
	wg.Add(2)
	var decideErr, cancelErr error
	var approved protocol.AccessRequest
	go func() {
		defer wg.Done()
		approved, decideErr = fx.decisions.DecideRequest(fx.ctx, owner, fx.request.ID, decision)
	}()
	go func() {
		defer wg.Done()
		_, cancelErr = fx.requests.CancelRequest(fx.ctx, requester, fx.request.ID)
	}()
	wg.Wait()

	if decideErr != nil && cancelErr != nil {
		t.Fatalf("核准=%v 撤回=%v，應只有一方成功", decideErr, cancelErr)
	}
	if decideErr == nil && cancelErr == nil {
		t.Fatal("核准與撤回不得同時成功")
	}
	state := readDecisionState(t, fx)
	if state != "approved" && state != "cancelled" {
		t.Fatalf("終態=%s", state)
	}
	if state == "approved" && fx.delivery.callCount("publish") != 1 {
		t.Fatal("核准勝出時應 publish 一次")
	}
	if state == "cancelled" && fx.delivery.callCount("publish") != 0 {
		t.Fatal("撤回勝出時不得 publish")
	}
	if countReceipts(t, fx, "access.resolved") != 1 {
		t.Fatalf("決定收據數=%d，期望 1", countReceipts(t, fx, "access.resolved"))
	}
	if decideErr == nil && approved.State != state {
		t.Fatalf("回傳狀態=%s 與SQL=%s 不一致", approved.State, state)
	}
}

func approveForDownload(t *testing.T, fx *decisionFixture) protocol.Delivery {
	t.Helper()
	approved, err := fx.decisions.DecideRequest(fx.ctx, fx.principal(decisionOwner, "member"), fx.request.ID, decisionSpec())
	if err != nil {
		t.Fatalf("DecideRequest: %v", err)
	}
	return *approved.Delivery
}

func TestOnlyRequesterDownloads(t *testing.T) {
	fx := newDecisionFixture(t)
	delivery := approveForDownload(t, fx)
	if _, _, err := fx.decisions.Download(fx.ctx, fx.principal(decisionUser, "member"), delivery.ID, "report.txt"); err != nil {
		t.Fatalf("requester Download: %v", err)
	}
	for _, userID := range []string{decisionOwner, decisionAdmin} {
		principal := fx.principal(userID, "admin")
		if _, err := fx.decisions.GetDelivery(fx.ctx, principal, delivery.ID); !hasErrorCode(err, "not_found") {
			t.Fatalf("%s GetDelivery 應 not_found，實際 %v", userID, err)
		}
		if _, _, err := fx.decisions.Download(fx.ctx, principal, delivery.ID, "report.txt"); !hasErrorCode(err, "not_found") {
			t.Fatalf("%s Download 應 not_found，實際 %v", userID, err)
		}
	}
	if fx.delivery.callCount("open") != 1 {
		t.Fatalf("OpenDelivery 呼叫數=%d，期望只有 requester 一次", fx.delivery.callCount("open"))
	}
	if countReceipts(t, fx, "downloaded") != 1 {
		t.Fatal("只有授權下載寫一次 downloaded 收據")
	}
}

func TestReceiptBeforeFileRead(t *testing.T) {
	fx := newDecisionFixture(t)
	delivery := approveForDownload(t, fx)
	fx.delivery.mu.Lock()
	fx.delivery.openErr = errors.New("讀取失敗")
	fx.delivery.mu.Unlock()
	if _, _, err := fx.decisions.Download(fx.ctx, fx.principal(decisionUser, "member"), delivery.ID, "report.txt"); err == nil {
		t.Fatal("Download 讀檔失敗應回錯誤")
	}
	if countReceipts(t, fx, "downloaded") != 1 {
		t.Fatal("讀檔前應已寫入 downloaded 收據")
	}
	if fx.delivery.callCount("open") != 1 {
		t.Fatal("OpenDelivery 應被呼叫一次")
	}
	receipts, err := fx.requests.Receipts(fx.ctx, "", 32)
	if err != nil {
		t.Fatalf("Receipts: %v", err)
	}
	var downloaded protocol.Receipt
	for _, receipt := range receipts {
		if receipt.Action == "downloaded" {
			downloaded = receipt
		}
	}
	if downloaded.ID == "" || downloaded.ActorUserID != decisionUser || downloaded.TargetUserID != decisionOwner {
		t.Fatalf("下載收據=%+v", downloaded)
	}
	var detail map[string]string
	if err := json.Unmarshal(downloaded.DetailJSON, &detail); err != nil {
		t.Fatalf("解析收據內容: %v", err)
	}
	if detail["delivery_id"] != delivery.ID || detail["name"] != "report.txt" {
		t.Fatalf("收據內容=%v", detail)
	}
}

func TestDownloadHashFailure(t *testing.T) {
	fx := newDecisionFixture(t)
	delivery := approveForDownload(t, fx)
	fx.delivery.mu.Lock()
	fx.delivery.openErr = files.ErrConflict
	fx.delivery.mu.Unlock()
	_, _, err := fx.decisions.Download(fx.ctx, fx.principal(decisionUser, "member"), delivery.ID, "report.txt")
	if !hasErrorCode(err, "conflict") {
		t.Fatalf("hash 失敗應回 conflict，實際 %v", err)
	}
	if countReceipts(t, fx, "downloaded") != 1 {
		t.Fatal("hash 失敗仍須保留下載授權收據")
	}
	if fx.delivery.callCount("open") != 1 {
		t.Fatal("OpenDelivery 應被呼叫一次")
	}
}
