package messaging_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/domain/messaging"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/bus"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

type fakeBots struct {
	mu   sync.Mutex
	bots map[string]protocol.Bot
}

func newFakeBots() *fakeBots {
	return &fakeBots{bots: map[string]protocol.Bot{}}
}

func (f *fakeBots) set(ownerID string, bot protocol.Bot) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bots[ownerID] = bot
}

func (f *fakeBots) Main(_ context.Context, ownerID string) (protocol.Bot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	bot, ok := f.bots[ownerID]
	if !ok {
		return protocol.Bot{}, &protocol.Error{Code: "not_found", MessageKey: "errors.not_found"}
	}
	return bot, nil
}

type fakeWorkspaces struct {
	mu             sync.Mutex
	versions       map[string]map[string]protocol.Workspace
	freezeVersions []string
	freezeCount    int
}

func newFakeWorkspaces() *fakeWorkspaces {
	return &fakeWorkspaces{versions: map[string]map[string]protocol.Workspace{}}
}

func (f *fakeWorkspaces) add(ownerID, version string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.versions[ownerID] == nil {
		f.versions[ownerID] = map[string]protocol.Workspace{}
	}
	f.versions[ownerID][version] = protocol.Workspace{
		Version:     version,
		OwnerUserID: ownerID,
		Root:        "/tmp/alca-test/" + ownerID + "/" + version,
	}
}

func (f *fakeWorkspaces) setFreezeVersions(versions ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.freezeVersions = append([]string(nil), versions...)
	f.freezeCount = 0
}

func (f *fakeWorkspaces) freezeCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.freezeCount
}

func (f *fakeWorkspaces) Workspace(_ context.Context, ownerID, version string) (protocol.Workspace, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	workspace, ok := f.versions[ownerID][version]
	if !ok {
		return protocol.Workspace{}, errors.New("workspace not found")
	}
	return workspace, nil
}

func (f *fakeWorkspaces) FreezeWorkspace(_ context.Context, p protocol.Principal, _ string) (protocol.Workspace, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.freezeCount++
	version := fmt.Sprintf("ver_empty_%d", f.freezeCount)
	if f.freezeCount <= len(f.freezeVersions) {
		version = f.freezeVersions[f.freezeCount-1]
	}
	if f.versions[p.UserID] == nil {
		f.versions[p.UserID] = map[string]protocol.Workspace{}
	}
	workspace := protocol.Workspace{
		Version:     version,
		OwnerUserID: p.UserID,
		Root:        "/tmp/alca-test/" + p.UserID + "/" + version,
	}
	f.versions[p.UserID][version] = workspace
	return workspace, nil
}

type publishRecord struct {
	event       bus.Event
	goroutineID int
}

// recordingPublisher 記錄呼叫 Publish 的 goroutine 與順序，再交給真的 bus.Client 驗證登記表。
type recordingPublisher struct {
	next    *bus.Client
	mu      sync.Mutex
	records []publishRecord
}

func (p *recordingPublisher) Publish(ctx context.Context, ev bus.Event) error {
	p.mu.Lock()
	p.records = append(p.records, publishRecord{event: ev, goroutineID: currentGoroutineID()})
	p.mu.Unlock()
	return p.next.Publish(ctx, ev)
}

func (p *recordingPublisher) snapshot() []publishRecord {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]publishRecord(nil), p.records...)
}

func currentGoroutineID() int {
	var buf [64]byte
	n := runtime.Stack(buf[:], false)
	fields := strings.Fields(string(buf[:n]))
	if len(fields) < 2 {
		return 0
	}
	id, err := strconv.Atoi(fields[1])
	if err != nil {
		return 0
	}
	return id
}

type fixture struct {
	ctx        context.Context
	service    *messaging.Service
	db         *store.DB
	bots       *fakeBots
	workspaces *fakeWorkspaces
	events     *recordingPublisher
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "messaging.db"), store.Options{})
	if err != nil {
		t.Fatalf("開啟資料庫: %v", err)
	}
	if err := db.Migrate(ctx, []store.MigrationSet{messaging.Migrations()}); err != nil {
		t.Fatalf("執行 migration: %v", err)
	}
	bots := newFakeBots()
	workspaces := newFakeWorkspaces()
	busInstance := bus.New()
	recorder := &recordingPublisher{next: busInstance.For("messaging")}
	service := messaging.New(db, bots, workspaces, recorder)
	t.Cleanup(func() {
		_ = busInstance.Close(ctx)
		_ = db.Close()
	})
	bots.set("usr_alice", protocol.Bot{ID: "bot_main_alice", OwnerID: "usr_alice", Name: "主 bot", Kind: "main"})
	workspaces.add("usr_alice", "v1")
	workspaces.add("usr_alice", "v2")
	return &fixture{ctx: ctx, service: service, db: db, bots: bots, workspaces: workspaces, events: recorder}
}

func testPrincipal(userID, role string) protocol.Principal {
	return protocol.Principal{
		UserID:       userID,
		DeviceID:     "dev_" + userID,
		Role:         role,
		Capabilities: []string{"room.read", "room.post"},
	}
}

func (fx *fixture) createRoom(t *testing.T, ownerID, clientID, title, version string) protocol.Room {
	t.Helper()
	room, err := fx.service.CreateRoom(fx.ctx, testPrincipal(ownerID, "member"), clientID, title, version)
	if err != nil {
		t.Fatalf("CreateRoom(%s): %v", clientID, err)
	}
	return room
}

func hasCode(err error, code string) bool {
	var protoErr *protocol.Error
	return errors.As(err, &protoErr) && protoErr != nil && protoErr.Code == code
}

func TestConcurrentSequencesAndReplayConflict(t *testing.T) {
	fx := newFixture(t)
	p := testPrincipal("usr_alice", "member")
	room := fx.createRoom(t, "usr_alice", "room-create-1", "測試房間", "v1")

	const total = 20
	var wg sync.WaitGroup
	seqs := make(chan int64, total)
	errs := make(chan error, total)
	for i := 0; i < total; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			msg, err := fx.service.Post(fx.ctx, p, room.ID, protocol.NewMessage{
				ClientID: fmt.Sprintf("client-%02d", i),
				Text:     fmt.Sprintf("訊息 %d", i),
			})
			if err != nil {
				errs <- err
				return
			}
			if msg.WorkspaceVersion != "v1" {
				errs <- fmt.Errorf("未指定版本應採房間版本 v1，實際 %q", msg.WorkspaceVersion)
				return
			}
			seqs <- msg.Seq
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("並發 Post 失敗: %v", err)
	}
	close(seqs)
	got := make([]int64, 0, total)
	for seq := range seqs {
		got = append(got, seq)
	}
	sort.Slice(got, func(i, j int) bool { return got[i] < got[j] })
	for i, seq := range got {
		if seq != int64(i+1) {
			t.Fatalf("並發序號應連續為 1..%d，實際 %v", total, got)
		}
	}

	// 同鍵同內容並發重送只會有一筆，全部回同一 ID/seq。
	const replays = 8
	ids := make(chan string, replays)
	replaySeqs := make(chan int64, replays)
	replayErrs := make(chan error, replays)
	for i := 0; i < replays; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			msg, err := fx.service.Post(fx.ctx, p, room.ID, protocol.NewMessage{ClientID: "same-key", Text: "重送內容"})
			if err != nil {
				replayErrs <- err
				return
			}
			ids <- msg.ID
			replaySeqs <- msg.Seq
		}()
	}
	wg.Wait()
	close(replayErrs)
	for err := range replayErrs {
		t.Fatalf("並發重送失敗: %v", err)
	}
	close(ids)
	close(replaySeqs)
	var firstID string
	var firstSeq int64
	for id := range ids {
		if firstID == "" {
			firstID = id
		}
		if id != firstID {
			t.Fatalf("同鍵重送回不同 ID: %q 與 %q", firstID, id)
		}
	}
	for seq := range replaySeqs {
		if firstSeq == 0 {
			firstSeq = seq
		}
		if seq != firstSeq {
			t.Fatalf("同鍵重送回不同 seq: %d 與 %d", firstSeq, seq)
		}
	}

	if _, err := fx.service.Post(fx.ctx, p, room.ID, protocol.NewMessage{ClientID: "same-key", Text: "不同內容"}); !hasCode(err, "conflict") {
		t.Fatalf("同鍵不同文字應回 conflict，實際 %v", err)
	}
	if _, err := fx.service.Post(fx.ctx, p, room.ID, protocol.NewMessage{ClientID: "same-key", Text: "重送內容", WorkspaceVersion: "v1"}); !hasCode(err, "conflict") {
		t.Fatalf("同鍵不同版本應回 conflict，實際 %v", err)
	}
	updated, err := fx.service.GetRoom(fx.ctx, p, room.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.LastSeq != total+1 {
		t.Fatalf("last_seq=%d，期望 %d", updated.LastSeq, total+1)
	}
	var count int
	if err := fx.db.Read(fx.ctx).QueryRowContext(fx.ctx,
		`SELECT COUNT(*) FROM messaging_messages WHERE owner_user_id = ? AND room_id = ? AND client_id = 'same-key'`,
		"usr_alice", room.ID,
	).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("同鍵重送寫入 %d 筆，期望 1 筆", count)
	}
}

func TestReplayOmittedVersionAfterRoomChange(t *testing.T) {
	fx := newFixture(t)
	p := testPrincipal("usr_alice", "member")
	room := fx.createRoom(t, "usr_alice", "room-create", "換版本", "v1")

	first, err := fx.service.Post(fx.ctx, p, room.ID, protocol.NewMessage{ClientID: "c1", Text: "第一則"})
	if err != nil {
		t.Fatal(err)
	}
	if first.WorkspaceVersion != "v1" {
		t.Fatalf("省略版本應保存房間當時版本 v1，實際 %q", first.WorkspaceVersion)
	}
	second, err := fx.service.Post(fx.ctx, p, room.ID, protocol.NewMessage{ClientID: "c2", Text: "換版本", WorkspaceVersion: "v2"})
	if err != nil {
		t.Fatal(err)
	}
	if second.WorkspaceVersion != "v2" {
		t.Fatalf("指定版本應保存 v2，實際 %q", second.WorkspaceVersion)
	}
	updated, err := fx.service.GetRoom(fx.ctx, p, room.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.WorkspaceVersion != "v2" {
		t.Fatalf("房間選定版本應更新為 v2，實際 %q", updated.WorkspaceVersion)
	}

	// 原始請求省略版本，重送也省略版本：即使房間已換 v2，仍回原訊息。
	replay, err := fx.service.Post(fx.ctx, p, room.ID, protocol.NewMessage{ClientID: "c1", Text: "第一則"})
	if err != nil {
		t.Fatalf("重送省略版本應成功: %v", err)
	}
	if replay.ID != first.ID || replay.Seq != first.Seq || replay.WorkspaceVersion != "v1" {
		t.Fatalf("重送回原訊息不符: first=%+v replay=%+v", first, replay)
	}
	// 同鍵但補上版本，與原始請求不同 → conflict。
	if _, err := fx.service.Post(fx.ctx, p, room.ID, protocol.NewMessage{ClientID: "c1", Text: "第一則", WorkspaceVersion: "v1"}); !hasCode(err, "conflict") {
		t.Fatalf("同鍵不同可選版本應回 conflict，實際 %v", err)
	}
	// 新訊息省略版本 → 保存房間目前版本 v2。
	third, err := fx.service.Post(fx.ctx, p, room.ID, protocol.NewMessage{ClientID: "c3", Text: "目前版本"})
	if err != nil {
		t.Fatal(err)
	}
	if third.WorkspaceVersion != "v2" {
		t.Fatalf("新訊息應保存房間目前版本 v2，實際 %q", third.WorkspaceVersion)
	}
}

func TestHistoryThroughExcludesLaterMessage(t *testing.T) {
	fx := newFixture(t)
	p := testPrincipal("usr_alice", "member")
	room := fx.createRoom(t, "usr_alice", "room-create", "歷史", "v1")
	for i := 1; i <= 5; i++ {
		if _, err := fx.service.Post(fx.ctx, p, room.ID, protocol.NewMessage{
			ClientID: fmt.Sprintf("m%d", i),
			Text:     fmt.Sprintf("訊息 %d", i),
		}); err != nil {
			t.Fatal(err)
		}
	}

	got, err := fx.service.HistoryThrough(fx.ctx, "usr_alice", room.ID, 3, 200)
	if err != nil {
		t.Fatal(err)
	}
	assertSeqs(t, got, []int64{1, 2, 3})

	limited, err := fx.service.HistoryThrough(fx.ctx, "usr_alice", room.ID, 3, 2)
	if err != nil {
		t.Fatal(err)
	}
	assertSeqs(t, limited, []int64{2, 3})

	history, err := fx.service.History(fx.ctx, p, room.ID, 4, 2)
	if err != nil {
		t.Fatal(err)
	}
	assertSeqs(t, history, []int64{2, 3})

	since, err := fx.service.Since(fx.ctx, "usr_alice", room.ID, 2, 10)
	if err != nil {
		t.Fatal(err)
	}
	assertSeqs(t, since, []int64{3, 4, 5})
}

func TestRespondersIgnoreBotFinal(t *testing.T) {
	fx := newFixture(t)
	p := testPrincipal("usr_alice", "member")
	room := fx.createRoom(t, "usr_alice", "room-create", "dm", "v1")
	human, err := fx.service.Post(fx.ctx, p, room.ID, protocol.NewMessage{ClientID: "human-1", Text: "請幫忙"})
	if err != nil {
		t.Fatal(err)
	}
	responders, err := fx.service.Responders(fx.ctx, "usr_alice", room.ID, human.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(responders) != 1 || responders[0] != "bot_main_alice" {
		t.Fatalf("人訊息在 dm 應回主 bot，實際 %v", responders)
	}

	final, err := fx.service.PostFinal(fx.ctx, "usr_alice", room.ID, "run_1", "bot_main_alice", "完成")
	if err != nil {
		t.Fatal(err)
	}
	if final.AuthorKind != "bot" || final.AuthorID != "bot_main_alice" || final.RunID != "run_1" || final.ClientID != "run:run_1:final" {
		t.Fatalf("最終回覆欄位不符: %+v", final)
	}
	responders, err = fx.service.Responders(fx.ctx, "usr_alice", room.ID, final.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(responders) != 0 {
		t.Fatalf("bot 訊息不得觸發回覆迴圈，實際 responders=%v", responders)
	}
}

func TestOwnerAndAdminCannotReadOtherRoom(t *testing.T) {
	fx := newFixture(t)
	fx.bots.set("usr_bob", protocol.Bot{ID: "bot_main_bob", OwnerID: "usr_bob", Name: "主 bot", Kind: "main"})
	fx.workspaces.add("usr_bob", "v1")
	room := fx.createRoom(t, "usr_alice", "room-create", "Alice 的房間", "v1")
	if _, err := fx.service.Post(fx.ctx, testPrincipal("usr_alice", "member"), room.ID, protocol.NewMessage{ClientID: "a1", Text: "私人訊息"}); err != nil {
		t.Fatal(err)
	}

	for _, role := range []string{"member", "admin", "owner"} {
		intruder := testPrincipal("usr_bob", role)
		if _, err := fx.service.GetRoom(fx.ctx, intruder, room.ID); !hasCode(err, "not_found") {
			t.Fatalf("role=%s GetRoom 應回 not_found，實際 %v", role, err)
		}
		if _, err := fx.service.History(fx.ctx, intruder, room.ID, 0, 50); !hasCode(err, "not_found") {
			t.Fatalf("role=%s History 應回 not_found，實際 %v", role, err)
		}
		if _, err := fx.service.Post(fx.ctx, intruder, room.ID, protocol.NewMessage{ClientID: "b1", Text: "偷看"}); !hasCode(err, "not_found") {
			t.Fatalf("role=%s Post 應回 not_found，實際 %v", role, err)
		}
		rooms, err := fx.service.ListRooms(fx.ctx, intruder)
		if err != nil {
			t.Fatal(err)
		}
		for _, listed := range rooms {
			if listed.ID == room.ID {
				t.Fatalf("role=%s ListRooms 不得列出他人房間", role)
			}
		}
	}

	if messages, err := fx.service.Since(fx.ctx, "usr_bob", room.ID, 0, 50); err != nil || len(messages) != 0 {
		t.Fatalf("Since 跨擁有者應為空，實際 len=%d err=%v", len(messages), err)
	}
	if messages, err := fx.service.HistoryThrough(fx.ctx, "usr_bob", room.ID, 100, 50); err != nil || len(messages) != 0 {
		t.Fatalf("HistoryThrough 跨擁有者應為空，實際 len=%d err=%v", len(messages), err)
	}
	if _, err := fx.service.Responders(fx.ctx, "usr_bob", room.ID, "msg_missing"); !hasCode(err, "not_found") {
		t.Fatalf("Responders 跨擁有者應回 not_found，實際 %v", err)
	}
}

func TestFinalKeyRecoversSameMessage(t *testing.T) {
	fx := newFixture(t)
	room := fx.createRoom(t, "usr_alice", "room-create", "最終回覆", "v1")
	first, err := fx.service.PostFinal(fx.ctx, "usr_alice", room.ID, "run_42", "bot_main_alice", "最終答案")
	if err != nil {
		t.Fatal(err)
	}
	replay, err := fx.service.PostFinal(fx.ctx, "usr_alice", room.ID, "run_42", "bot_main_alice", "最終答案")
	if err != nil {
		t.Fatalf("相同最終回覆重送應成功: %v", err)
	}
	if replay.ID != first.ID || replay.Seq != first.Seq {
		t.Fatalf("重送應回同一訊息: first=%+v replay=%+v", first, replay)
	}
	if _, err := fx.service.PostFinal(fx.ctx, "usr_alice", room.ID, "run_42", "bot_main_alice", "不同答案"); !hasCode(err, "conflict") {
		t.Fatalf("相同鍵不同內容應回 conflict，實際 %v", err)
	}
	recovered, err := fx.service.FinalByRun(fx.ctx, "usr_alice", room.ID, "run_42")
	if err != nil {
		t.Fatalf("FinalByRun: %v", err)
	}
	if recovered.ID != first.ID || recovered.Text != "最終答案" || recovered.RunID != "run_42" {
		t.Fatalf("FinalByRun 回傳不符: %+v", recovered)
	}
	if _, err := fx.service.FinalByRun(fx.ctx, "usr_alice", room.ID, "run_unknown"); !hasCode(err, "not_found") {
		t.Fatalf("未知 run 應回 not_found，實際 %v", err)
	}
	if _, err := fx.service.FinalByRun(fx.ctx, "usr_alice", "room_other", "run_42"); !hasCode(err, "not_found") {
		t.Fatalf("不同房間不得找回最終回覆，實際 %v", err)
	}
	var count int
	if err := fx.db.Read(fx.ctx).QueryRowContext(fx.ctx,
		`SELECT COUNT(*) FROM messaging_messages WHERE owner_user_id = ? AND room_id = ? AND client_id = 'run:run_42:final'`,
		"usr_alice", room.ID,
	).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("最終回覆應只有一筆，實際 %d", count)
	}
}

func TestCreateRoomIdempotentAndDefaultEmptyWorkspace(t *testing.T) {
	fx := newFixture(t)
	fx.workspaces.setFreezeVersions("ver_empty_1", "ver_empty_2")
	p := testPrincipal("usr_alice", "member")
	room, err := fx.service.CreateRoom(fx.ctx, p, "create-empty", "空工作區", "")
	if err != nil {
		t.Fatalf("CreateRoom 空版本: %v", err)
	}
	if room.WorkspaceVersion != "ver_empty_1" {
		t.Fatalf("空版本應取得 frozen 空工作區版本 ver_empty_1，實際 %q", room.WorkspaceVersion)
	}
	if room.Kind != "dm" || room.LeadBotID != "bot_main_alice" || room.OwnerID != "usr_alice" || room.LastSeq != 0 {
		t.Fatalf("房間欄位不符: %+v", room)
	}

	replay, err := fx.service.CreateRoom(fx.ctx, p, "create-empty", "空工作區", "")
	if err != nil {
		t.Fatalf("CreateRoom 重送: %v", err)
	}
	if replay.ID != room.ID || replay.WorkspaceVersion != "ver_empty_1" {
		t.Fatalf("CreateRoom 重送應回原房間: %+v", replay)
	}
	if calls := fx.workspaces.freezeCalls(); calls != 1 {
		t.Fatalf("CreateRoom 重送不應重新解析空工作區，FreezeWorkspace 呼叫 %d 次", calls)
	}
	if _, err := fx.service.CreateRoom(fx.ctx, p, "create-empty", "別的標題", ""); !hasCode(err, "conflict") {
		t.Fatalf("同鍵不同標題應回 conflict，實際 %v", err)
	}
	if _, err := fx.service.CreateRoom(fx.ctx, p, "create-empty", "空工作區", "v1"); !hasCode(err, "conflict") {
		t.Fatalf("同鍵不同版本應回 conflict，實際 %v", err)
	}
	var members int
	if err := fx.db.Read(fx.ctx).QueryRowContext(fx.ctx,
		`SELECT COUNT(*) FROM messaging_room_members WHERE owner_user_id = ? AND room_id = ?`,
		"usr_alice", room.ID,
	).Scan(&members); err != nil {
		t.Fatal(err)
	}
	if members != 2 {
		t.Fatalf("dm 房間應有本人與主 bot 兩位成員，實際 %d", members)
	}
}

func TestWorkspaceVersionMustBelongToOwner(t *testing.T) {
	fx := newFixture(t)
	p := testPrincipal("usr_alice", "member")
	if _, err := fx.service.CreateRoom(fx.ctx, p, "create-missing", "測試", "v_missing"); !hasCode(err, "not_found") {
		t.Fatalf("不存在的工作區版本應回 not_found，實際 %v", err)
	}
	room := fx.createRoom(t, "usr_alice", "create-ok", "測試", "v1")
	if _, err := fx.service.Post(fx.ctx, p, room.ID, protocol.NewMessage{ClientID: "m1", Text: "hi", WorkspaceVersion: "v_missing"}); !hasCode(err, "not_found") {
		t.Fatalf("Post 指定不存在版本應回 not_found，實際 %v", err)
	}
	current, err := fx.service.GetRoom(fx.ctx, p, room.ID)
	if err != nil {
		t.Fatal(err)
	}
	if current.WorkspaceVersion != "v1" || current.LastSeq != 0 {
		t.Fatalf("失敗的 Post 不得改變房間版本或序號: %+v", current)
	}
}

func TestEventsPublishedAfterCommit(t *testing.T) {
	fx := newFixture(t)
	p := testPrincipal("usr_alice", "member")
	callerGoroutine := currentGoroutineID()
	assertPublished := func(t *testing.T, want int) []publishRecord {
		t.Helper()
		records := fx.events.snapshot()
		if len(records) != want {
			t.Fatalf("已發佈事件數 %d，期望 %d", len(records), want)
		}
		for i, record := range records {
			if record.goroutineID != callerGoroutine {
				t.Fatalf("第 %d 個事件 %s 在 goroutine %d 發佈，期望呼叫端 goroutine %d", i, record.event.Type, record.goroutineID, callerGoroutine)
			}
		}
		return records
	}

	room := fx.createRoom(t, "usr_alice", "room-create", "事件", "v1")
	records := assertPublished(t, 1)
	if records[0].event.Type != bus.RoomCreated {
		t.Fatalf("第一個事件應為 room.created，實際 %s", records[0].event.Type)
	}
	if len(records[0].event.UserIDs) != 1 || records[0].event.UserIDs[0] != "usr_alice" {
		t.Fatalf("room.created user_ids=%v", records[0].event.UserIDs)
	}

	// 房間重送不重複發事件。
	if _, err := fx.service.CreateRoom(fx.ctx, p, "room-create", "事件", "v1"); err != nil {
		t.Fatal(err)
	}
	assertPublished(t, 1)

	msg, err := fx.service.Post(fx.ctx, p, room.ID, protocol.NewMessage{ClientID: "m1", Text: "第一則"})
	if err != nil {
		t.Fatal(err)
	}
	records = assertPublished(t, 2)
	if records[1].event.Type != bus.MessageCreated {
		t.Fatalf("第二個事件應為 message.created，實際 %s", records[1].event.Type)
	}
	var payload bus.MessageCreatedEvent
	if err := json.Unmarshal(records[1].event.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.RoomID != room.ID || payload.MessageID != msg.ID || payload.Author != "usr_alice" {
		t.Fatalf("message.created payload 不符: %+v", payload)
	}

	// 指定新版本：同一個 goroutine 先同步呼叫 room.updated 的 Publish，再呼叫 message.created。
	if _, err := fx.service.Post(fx.ctx, p, room.ID, protocol.NewMessage{ClientID: "m2", Text: "換版本", WorkspaceVersion: "v2"}); err != nil {
		t.Fatal(err)
	}
	records = assertPublished(t, 4)
	if records[2].event.Type != bus.RoomUpdated || records[3].event.Type != bus.MessageCreated {
		t.Fatalf("換版本事件呼叫順序應為 room.updated、message.created，實際 %s、%s", records[2].event.Type, records[3].event.Type)
	}

	// 最終回覆也發 message.created。
	if _, err := fx.service.PostFinal(fx.ctx, "usr_alice", room.ID, "run_1", "bot_main_alice", "完成"); err != nil {
		t.Fatal(err)
	}
	records = assertPublished(t, 5)
	if records[4].event.Type != bus.MessageCreated {
		t.Fatalf("最終回覆應發 message.created，實際 %s", records[4].event.Type)
	}
	var finalPayload bus.MessageCreatedEvent
	if err := json.Unmarshal(records[4].event.Payload, &finalPayload); err != nil {
		t.Fatal(err)
	}
	if finalPayload.Author != "bot_main_alice" || len(finalPayload.Mentions) != 0 {
		t.Fatalf("最終回覆事件 payload 不符: %+v", finalPayload)
	}

	// 重送不應再發事件；Publish 是同步呼叫，回傳後即可直接確認沒有新增。
	if _, err := fx.service.PostFinal(fx.ctx, "usr_alice", room.ID, "run_1", "bot_main_alice", "完成"); err != nil {
		t.Fatal(err)
	}
	assertPublished(t, 5)
}

func TestMessagesLoadedTenThousandLatestFifty(t *testing.T) {
	fx := newFixture(t)
	p := testPrincipal("usr_alice", "member")
	room := fx.createRoom(t, "usr_alice", "room-perf", "效能", "v1")
	now := time.Now().UTC().Format(time.RFC3339)
	if err := fx.db.Write(fx.ctx, func(tx *sql.Tx) error {
		stmt, err := tx.PrepareContext(fx.ctx, `
			INSERT INTO messaging_messages(id, owner_user_id, room_id, seq, client_id, author_kind, author_id, kind, body_json, mentions_json, run_id, chain_id, workspace_version, request_hash, created_at, edited_at)
			VALUES(?, ?, ?, ?, ?, 'user', ?, 'text', ?, '[]', NULL, NULL, ?, ?, ?, NULL)`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for i := 1; i <= 10000; i++ {
			body, _ := json.Marshal(map[string]string{"text": fmt.Sprintf("訊息 %d", i)})
			if _, err := stmt.ExecContext(fx.ctx,
				fmt.Sprintf("msg_perf_%05d", i), "usr_alice", room.ID, i,
				fmt.Sprintf("perf-%05d", i), "usr_alice", string(body), "v1", fmt.Sprintf("hash-%05d", i), now,
			); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(fx.ctx, `UPDATE messaging_rooms SET last_seq = 10000 WHERE owner_id = ? AND id = ?`, "usr_alice", room.ID)
		return err
	}); err != nil {
		t.Fatalf("準備 1 萬筆訊息: %v", err)
	}

	start := time.Now()
	messages, err := fx.service.History(fx.ctx, p, room.ID, 0, 50)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 50 {
		t.Fatalf("最新 50 則長度 %d", len(messages))
	}
	if messages[0].Seq != 9951 || messages[49].Seq != 10000 {
		t.Fatalf("最新 50 則序號範圍 %d..%d", messages[0].Seq, messages[49].Seq)
	}
	t.Logf("1萬筆最新50則載入: %s（目標 ≤20ms）", elapsed)

	through, err := fx.service.HistoryThrough(fx.ctx, "usr_alice", room.ID, 10000, 500)
	if err != nil {
		t.Fatal(err)
	}
	if len(through) != 200 {
		t.Fatalf("HistoryThrough limit 應硬上界 200，實際 %d", len(through))
	}
	if through[0].Seq != 9801 || through[199].Seq != 10000 {
		t.Fatalf("HistoryThrough 上界範圍 %d..%d", through[0].Seq, through[199].Seq)
	}
}

func assertSeqs(t *testing.T, messages []protocol.Message, want []int64) {
	t.Helper()
	if len(messages) != len(want) {
		t.Fatalf("訊息數 %d，期望 %d（%v）", len(messages), len(want), want)
	}
	for i, message := range messages {
		if message.Seq != want[i] {
			t.Fatalf("第 %d 筆 seq=%d，期望 %d（全部 %v）", i, message.Seq, want[i], want)
		}
	}
}

func TestLastMessagesBatchAndOwnership(t *testing.T) {
	fx := newFixture(t)
	owner := testPrincipal("usr_alice", "member")
	first := fx.createRoom(t, "usr_alice", "last-1", "房間一", "v1")
	second := fx.createRoom(t, "usr_alice", "last-2", "房間二", "v1")
	empty := fx.createRoom(t, "usr_alice", "last-empty", "空房間", "v1")
	fx.bots.set("usr_bob", protocol.Bot{ID: "bot_main_bob", OwnerID: "usr_bob", Name: "Bob 主 bot", Kind: "main"})
	fx.workspaces.add("usr_bob", "v1")
	other := fx.createRoom(t, "usr_bob", "last-other", "別人房間", "v1")

	if _, err := fx.service.Post(fx.ctx, owner, first.ID, protocol.NewMessage{ClientID: "m1", Text: "第一則"}); err != nil {
		t.Fatalf("Post first: %v", err)
	}
	longText := strings.Repeat("字", 160) + "\n尾段"
	latest, err := fx.service.Post(fx.ctx, owner, first.ID, protocol.NewMessage{ClientID: "m2", Text: longText})
	if err != nil {
		t.Fatalf("Post latest: %v", err)
	}
	if _, err := fx.service.Post(fx.ctx, owner, second.ID, protocol.NewMessage{ClientID: "m3", Text: "另一房間"}); err != nil {
		t.Fatalf("Post second: %v", err)
	}

	roomIDs := []string{first.ID, second.ID, empty.ID, other.ID}
	got, err := fx.service.LastMessages(fx.ctx, "usr_alice", roomIDs)
	if err != nil {
		t.Fatalf("LastMessages: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("LastMessages 結果數=%d，預期 2：%+v", len(got), got)
	}
	firstSummary := got[first.ID]
	if firstSummary.ID != latest.ID || firstSummary.AuthorKind != "user" || firstSummary.Preview != strings.Repeat("字", 140) {
		t.Fatalf("第一房間摘要=%+v", firstSummary)
	}
	if got[second.ID].Preview != "另一房間" {
		t.Fatalf("第二房間摘要=%+v", got[second.ID])
	}
	if _, ok := got[other.ID]; ok {
		t.Fatal("不得回傳別人的房間摘要")
	}
}

func BenchmarkLastMessages100Rooms(b *testing.B) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(b.TempDir(), "messaging.db"), store.Options{})
	if err != nil {
		b.Fatalf("store.Open: %v", err)
	}
	defer db.Close()
	if err := db.Migrate(ctx, []store.MigrationSet{messaging.Migrations()}); err != nil {
		b.Fatalf("Migrate: %v", err)
	}
	bots := newFakeBots()
	workspaces := newFakeWorkspaces()
	busInstance := bus.New()
	defer busInstance.Close(ctx)
	service := messaging.New(db, bots, workspaces, busInstance.For("messaging"))
	bots.set("usr_alice", protocol.Bot{ID: "bot_main_alice", OwnerID: "usr_alice", Name: "主 bot", Kind: "main"})
	workspaces.add("usr_alice", "v1")
	p := testPrincipal("usr_alice", "member")
	roomIDs := make([]string, 0, 100)
	for index := 0; index < 100; index++ {
		room, err := service.CreateRoom(ctx, p, fmt.Sprintf("bench-room-%03d", index), fmt.Sprintf("房間 %d", index), "v1")
		if err != nil {
			b.Fatalf("CreateRoom: %v", err)
		}
		roomIDs = append(roomIDs, room.ID)
		for message := 0; message < 3; message++ {
			if _, err := service.Post(ctx, p, room.ID, protocol.NewMessage{
				ClientID: fmt.Sprintf("bench-%03d-%d", index, message), Text: "測試訊息",
			}); err != nil {
				b.Fatalf("Post: %v", err)
			}
		}
	}
	b.ResetTimer()
	for iteration := 0; iteration < b.N; iteration++ {
		got, err := service.LastMessages(ctx, "usr_alice", roomIDs)
		if err != nil {
			b.Fatalf("LastMessages: %v", err)
		}
		if len(got) != 100 {
			b.Fatalf("LastMessages 結果數=%d，預期 100", len(got))
		}
	}
}
