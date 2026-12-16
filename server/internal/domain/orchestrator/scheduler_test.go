package orchestrator_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/domain/messaging"
	"github.com/ihsieh31/alca-bots/server/internal/domain/orchestrator"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/bus"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

const (
	schedAlice = "usr_alice"
	schedBob   = "usr_bob"
)

type schedUsers struct {
	mu         sync.Mutex
	active     []protocol.User
	principals map[string]protocol.Principal
}

func newSchedUsers() *schedUsers {
	return &schedUsers{principals: map[string]protocol.Principal{}}
}

func (u *schedUsers) add(userID string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.active = append(u.active, protocol.User{
		ID: userID, Name: userID, DisplayName: userID, Role: "member", State: "active",
	})
	u.principals[userID] = protocol.Principal{
		UserID:       userID,
		Role:         "member",
		Capabilities: []string{"room.read", "room.post"},
	}
}

func (u *schedUsers) ActiveUsers(context.Context) ([]protocol.User, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]protocol.User(nil), u.active...), nil
}

func (u *schedUsers) Principal(_ context.Context, userID string) (protocol.Principal, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	principal, ok := u.principals[userID]
	if !ok {
		return protocol.Principal{}, &protocol.Error{Code: "forbidden", MessageKey: "errors.forbidden"}
	}
	return principal, nil
}

func (u *schedUsers) GetUser(_ context.Context, userID string) (protocol.User, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, user := range u.active {
		if user.ID == userID {
			return user, nil
		}
	}
	return protocol.User{}, &protocol.Error{Code: "not_found", MessageKey: "errors.not_found"}
}

func (u *schedUsers) PendingDisables(context.Context) ([]protocol.User, error) {
	return []protocol.User{}, nil
}

func (u *schedUsers) FinishDisable(context.Context, string) error { return nil }

type schedPolicies struct {
	mu           sync.Mutex
	defaultLimit int
	limits       map[string]int
}

func newSchedPolicies(defaultLimit int) *schedPolicies {
	return &schedPolicies{defaultLimit: defaultLimit, limits: map[string]int{}}
}

func (p *schedPolicies) setLimit(userID string, limit int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.limits[userID] = limit
}

func (p *schedPolicies) Effective(_ context.Context, userID string) (protocol.Policy, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	limit := p.defaultLimit
	if value, ok := p.limits[userID]; ok {
		limit = value
	}
	return protocol.Policy{MaxConcurrentRuns: limit}, nil
}

func (p *schedPolicies) RecordUsage(context.Context, protocol.UsageRecord) error { return nil }

type schedBots struct {
	mu   sync.Mutex
	bots map[string]protocol.Bot
}

func newSchedBots() *schedBots {
	return &schedBots{bots: map[string]protocol.Bot{}}
}

func (b *schedBots) set(ownerID string, bot protocol.Bot) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.bots[ownerID] = bot
}

func (b *schedBots) Main(_ context.Context, ownerID string) (protocol.Bot, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	bot, ok := b.bots[ownerID]
	if !ok {
		return protocol.Bot{}, &protocol.Error{Code: "not_found", MessageKey: "errors.not_found"}
	}
	return bot, nil
}

type schedWorkspaces struct {
	mu       sync.Mutex
	versions map[string]map[string]protocol.Workspace
}

func newSchedWorkspaces() *schedWorkspaces {
	return &schedWorkspaces{versions: map[string]map[string]protocol.Workspace{}}
}

func (w *schedWorkspaces) add(ownerID, version string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.versions[ownerID] == nil {
		w.versions[ownerID] = map[string]protocol.Workspace{}
	}
	w.versions[ownerID][version] = protocol.Workspace{
		Version: version, OwnerUserID: ownerID,
		Root: "/tmp/alca-test/" + ownerID + "/" + version,
	}
}

func (w *schedWorkspaces) Workspace(_ context.Context, ownerID, version string) (protocol.Workspace, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	workspace, ok := w.versions[ownerID][version]
	if !ok {
		return protocol.Workspace{}, errors.New("workspace not found")
	}
	return workspace, nil
}

func (w *schedWorkspaces) FreezeWorkspace(_ context.Context, p protocol.Principal, _ string) (protocol.Workspace, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	version := "ver_frozen"
	if w.versions[p.UserID] == nil {
		w.versions[p.UserID] = map[string]protocol.Workspace{}
	}
	workspace := protocol.Workspace{
		Version: version, OwnerUserID: p.UserID,
		Root: "/tmp/alca-test/" + p.UserID + "/" + version,
	}
	w.versions[p.UserID][version] = workspace
	return workspace, nil
}

type controlledRunner struct {
	mu          sync.Mutex
	started     []protocol.Run
	active      int
	peak        int
	ownerActive map[string]int
	ownerPeak   map[string]int
	pairActive  map[string]int
	pairPeak    map[string]int
	gates       map[string]chan struct{}
	running     map[string]bool
	cancelled   int
	onFinish    func(protocol.Run) error
	finishErr   error
}

func newControlledRunner() *controlledRunner {
	return &controlledRunner{
		ownerActive: map[string]int{},
		ownerPeak:   map[string]int{},
		pairActive:  map[string]int{},
		pairPeak:    map[string]int{},
		gates:       map[string]chan struct{}{},
		running:     map[string]bool{},
	}
}

func (r *controlledRunner) Execute(ctx context.Context, run protocol.Run) error {
	gate := make(chan struct{})
	pair := run.RoomID + "|" + run.BotID

	r.mu.Lock()
	r.started = append(r.started, run)
	r.active++
	if r.active > r.peak {
		r.peak = r.active
	}
	r.ownerActive[run.OwnerUserID]++
	if r.ownerActive[run.OwnerUserID] > r.ownerPeak[run.OwnerUserID] {
		r.ownerPeak[run.OwnerUserID] = r.ownerActive[run.OwnerUserID]
	}
	r.pairActive[pair]++
	if r.pairActive[pair] > r.pairPeak[pair] {
		r.pairPeak[pair] = r.pairActive[pair]
	}
	r.gates[run.ID] = gate
	r.running[run.ID] = true
	r.mu.Unlock()

	cancelled := false
	select {
	case <-gate:
	case <-ctx.Done():
		cancelled = true
	}
	var finishErr error
	if !cancelled && r.onFinish != nil {
		finishErr = r.onFinish(run)
	}

	r.mu.Lock()
	if cancelled {
		r.cancelled++
	}
	if finishErr != nil && r.finishErr == nil {
		r.finishErr = finishErr
	}
	r.active--
	r.ownerActive[run.OwnerUserID]--
	r.pairActive[pair]--
	delete(r.running, run.ID)
	r.mu.Unlock()
	if cancelled {
		return ctx.Err()
	}
	return finishErr
}

func (r *controlledRunner) release(runID string) {
	r.mu.Lock()
	gate, ok := r.gates[runID]
	if ok {
		delete(r.gates, runID)
	}
	r.mu.Unlock()
	if ok {
		close(gate)
	}
}

func (r *controlledRunner) releaseAll() {
	r.mu.Lock()
	gates := make([]chan struct{}, 0, len(r.gates))
	for id, gate := range r.gates {
		gates = append(gates, gate)
		delete(r.gates, id)
	}
	r.mu.Unlock()
	for _, gate := range gates {
		close(gate)
	}
}

func (r *controlledRunner) startedRuns() []protocol.Run {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]protocol.Run(nil), r.started...)
}

func (r *controlledRunner) startedCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.started)
}

func (r *controlledRunner) activeCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.active
}

func (r *controlledRunner) waitStarted(t *testing.T, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for r.startedCount() < want {
		if time.Now().After(deadline) {
			t.Fatalf("等待 runner 啟動 %d 個 run 逾時，實際 %d", want, r.startedCount())
		}
		time.Sleep(time.Millisecond)
	}
}

func (r *controlledRunner) waitInactive(t *testing.T, runID string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		r.mu.Lock()
		running := r.running[runID]
		finishErr := r.finishErr
		r.mu.Unlock()
		if finishErr != nil {
			t.Fatalf("更新 run 狀態失敗: %v", finishErr)
		}
		if !running {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("等待 run %s 結束逾時", runID)
		}
		time.Sleep(time.Millisecond)
	}
}

func (r *controlledRunner) limits() (peak int, ownerPeak, pairPeak map[string]int, cancelled int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ownerCopy := make(map[string]int, len(r.ownerPeak))
	for key, value := range r.ownerPeak {
		ownerCopy[key] = value
	}
	pairCopy := make(map[string]int, len(r.pairPeak))
	for key, value := range r.pairPeak {
		pairCopy[key] = value
	}
	return r.peak, ownerCopy, pairCopy, r.cancelled
}

type schedFixture struct {
	ctx        context.Context
	db         *store.DB
	bus        *bus.Bus
	repo       *orchestrator.Repository
	messages   *messaging.Service
	users      *schedUsers
	policies   *schedPolicies
	bots       *schedBots
	workspaces *schedWorkspaces
	runner     *controlledRunner
	scheduler  *orchestrator.Scheduler
}

func newSchedFixture(t *testing.T, globalLimit int) *schedFixture {
	t.Helper()
	return newSchedFixtureWithOptions(t, orchestrator.SchedulerOptions{
		GlobalLimit:  globalLimit,
		ScanInterval: 10 * time.Millisecond,
	})
}

func newSchedFixtureWithOptions(t *testing.T, opts orchestrator.SchedulerOptions) *schedFixture {
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "scheduler.db"), store.Options{})
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := db.Migrate(ctx, []store.MigrationSet{messaging.Migrations(), orchestrator.Migrations()}); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	busInstance := bus.New()
	users := newSchedUsers()
	policies := newSchedPolicies(2)
	bots := newSchedBots()
	workspaces := newSchedWorkspaces()
	runner := newControlledRunner()
	runner.onFinish = func(run protocol.Run) error {
		return db.Write(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx,
				`UPDATE orchestrator_runs SET state = ? WHERE id = ?`,
				string(protocol.RunCompleted), run.ID)
			return err
		})
	}
	messages := messaging.New(db, bots, workspaces, busInstance.For("messaging"))
	repo := orchestrator.NewRepository(db)
	scheduler := orchestrator.NewScheduler(repo, messages, users, policies, runner, busInstance.For("orchestrator"), opts)
	fx := &schedFixture{
		ctx: ctx, db: db, bus: busInstance, repo: repo, messages: messages,
		users: users, policies: policies, bots: bots, workspaces: workspaces,
		runner: runner, scheduler: scheduler,
	}
	t.Cleanup(func() {
		runner.releaseAll()
		closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = scheduler.Close(closeCtx)
		_ = busInstance.Close(ctx)
		if err := db.Close(); err != nil {
			t.Errorf("db.Close: %v", err)
		}
	})
	return fx
}

func (fx *schedFixture) addUser(t *testing.T, userID, botID string) {
	t.Helper()
	fx.users.add(userID)
	fx.bots.set(userID, protocol.Bot{ID: botID, OwnerID: userID, Name: "主 bot", Kind: "main"})
	fx.workspaces.add(userID, "v1")
}

func schedPrincipal(userID string) protocol.Principal {
	return protocol.Principal{
		UserID:       userID,
		Role:         "member",
		Capabilities: []string{"room.read", "room.post"},
	}
}

func (fx *schedFixture) createRoom(t *testing.T, userID, clientID string) protocol.Room {
	t.Helper()
	room, err := fx.messages.CreateRoom(fx.ctx, schedPrincipal(userID), clientID, "房間 "+clientID, "v1")
	if err != nil {
		t.Fatalf("CreateRoom(%s): %v", clientID, err)
	}
	return room
}

func (fx *schedFixture) post(t *testing.T, userID, roomID, clientID, text string) protocol.Message {
	t.Helper()
	message, err := fx.messages.Post(fx.ctx, schedPrincipal(userID), roomID, protocol.NewMessage{
		ClientID: clientID,
		Text:     text,
	})
	if err != nil {
		t.Fatalf("Post(%s): %v", clientID, err)
	}
	return message
}

func (fx *schedFixture) scan(t *testing.T) {
	t.Helper()
	if err := fx.scheduler.Scan(fx.ctx); err != nil {
		t.Fatalf("Scan: %v", err)
	}
}

func (fx *schedFixture) scanUntilStarted(t *testing.T, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		fx.scan(t)
		if fx.runner.startedCount() >= want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("等待派發第 %d 個 run 逾時，實際 %d", want, fx.runner.startedCount())
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func (fx *schedFixture) assertNoNewRuns(t *testing.T, want int) {
	t.Helper()
	deadline := time.Now().Add(40 * time.Millisecond)
	for time.Now().Before(deadline) {
		fx.scan(t)
		if got := fx.runner.startedCount(); got != want {
			t.Fatalf("不應派發新 run：期望 %d，實際 %d", want, got)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestScanAfterCommitBeforePublishCrash(t *testing.T) {
	fx := newSchedFixture(t, 2)
	fx.addUser(t, schedAlice, "bot_alice")
	room := fx.createRoom(t, schedAlice, "room-create-1")

	// 訊息已提交但 bus 事件從未送到 orchestrator，等同提交後、發佈前重啟。
	msg1 := fx.post(t, schedAlice, room.ID, "m1", "第一則")
	msg2 := fx.post(t, schedAlice, room.ID, "m2", "第二則")

	fx.scan(t)
	fx.runner.waitStarted(t, 1)

	cursor, err := fx.repo.Cursor(fx.ctx, schedAlice, room.ID)
	if err != nil {
		t.Fatalf("Cursor: %v", err)
	}
	if cursor != 2 {
		t.Fatalf("游標=%d，期望 2", cursor)
	}

	runs, err := fx.repo.ListRuns(fx.ctx, schedAlice, room.ID)
	if err != nil {
		t.Fatalf("ListRuns: %v", err)
	}
	if len(runs) != 2 {
		t.Fatalf("run 數=%d，期望 2", len(runs))
	}
	if runs[0].TriggerMessageID != msg1.ID || runs[0].BotID != "bot_alice" || runs[0].State != protocol.RunQueued {
		t.Fatalf("第一個 run 不符：%+v", runs[0])
	}
	if runs[1].TriggerMessageID != msg2.ID || runs[1].TriggerSeq != 2 {
		t.Fatalf("第二個 run 不符：%+v", runs[1])
	}
	first := fx.runner.startedRuns()[0]
	if first.TriggerMessageID != msg1.ID {
		t.Fatalf("第一個應執行第一則訊息，得到 %+v", first)
	}
	// 同 (bot, room) 一次一個：放行第一個後才派第二個。
	fx.runner.release(first.ID)
	fx.runner.waitInactive(t, first.ID)
	fx.scanUntilStarted(t, 2)
	second := fx.runner.startedRuns()[1]
	if second.TriggerMessageID != msg2.ID || second.TriggerSeq != 2 {
		t.Fatalf("第二個應執行第二則訊息，得到 %+v", second)
	}

	// 網路逾時後重送同一則：不新增訊息與 run，游標不變。
	replay, err := fx.messages.Post(fx.ctx, schedPrincipal(schedAlice), room.ID, protocol.NewMessage{
		ClientID: "m1", Text: "第一則",
	})
	if err != nil {
		t.Fatalf("重送訊息: %v", err)
	}
	if replay.ID != msg1.ID || replay.Seq != msg1.Seq {
		t.Fatalf("重送應回原訊息：%+v", replay)
	}
	fx.assertNoNewRuns(t, 2)
	runsAfter, err := fx.repo.ListRuns(fx.ctx, schedAlice, room.ID)
	if err != nil {
		t.Fatalf("ListRuns: %v", err)
	}
	if len(runsAfter) != 2 {
		t.Fatalf("重掃後 run 數=%d，期望 2", len(runsAfter))
	}
	if cursorAfter, err := fx.repo.Cursor(fx.ctx, schedAlice, room.ID); err != nil || cursorAfter != 2 {
		t.Fatalf("重掃後游標=%d (err=%v)，期望 2", cursorAfter, err)
	}

	// 同 client_id 換內容回 conflict。
	if _, err := fx.messages.Post(fx.ctx, schedPrincipal(schedAlice), room.ID, protocol.NewMessage{
		ClientID: "m1", Text: "不同內容",
	}); err == nil {
		t.Fatal("同 client_id 不同內容應回 conflict")
	} else {
		requireProtocolError(t, err, "conflict")
	}
}

func TestRoundRobinPerUserAndGlobalLimits(t *testing.T) {
	t.Run("round_robin", func(t *testing.T) {
		fx := newSchedFixture(t, 1)
		fx.addUser(t, schedAlice, "bot_alice")
		fx.addUser(t, schedBob, "bot_bob")
		for i := 1; i <= 2; i++ {
			aliceRoom := fx.createRoom(t, schedAlice, fmt.Sprintf("room-alice-%d", i))
			bobRoom := fx.createRoom(t, schedBob, fmt.Sprintf("room-bob-%d", i))
			fx.post(t, schedAlice, aliceRoom.ID, fmt.Sprintf("a%d", i), fmt.Sprintf("A%d", i))
			fx.post(t, schedBob, bobRoom.ID, fmt.Sprintf("b%d", i), fmt.Sprintf("B%d", i))
		}

		fx.scanUntilStarted(t, 1)
		fx.runner.waitStarted(t, 1)
		started := fx.runner.startedRuns()
		if started[0].OwnerUserID != schedAlice {
			t.Fatalf("第一個應為 alice，得到 %+v", started[0])
		}

		// 每次只放行一個，下一個應輪到另一位成員。
		wantOwners := []string{schedBob, schedAlice, schedBob}
		for index, wantOwner := range wantOwners {
			previous := fx.runner.startedRuns()[index]
			fx.runner.release(previous.ID)
			fx.runner.waitInactive(t, previous.ID)
			fx.scanUntilStarted(t, index+2)
			got := fx.runner.startedRuns()[index+1]
			if got.OwnerUserID != wantOwner {
				t.Fatalf("第 %d 次輪流應為 %s，得到 %+v", index+2, wantOwner, got)
			}
		}
		last := fx.runner.startedRuns()[3]
		fx.runner.release(last.ID)
		fx.runner.waitInactive(t, last.ID)
		fx.assertNoNewRuns(t, 4)
		seen := map[string]bool{}
		for _, run := range fx.runner.startedRuns() {
			if seen[run.ID] {
				t.Fatalf("同一個 run 被重複派發：%+v", run)
			}
			seen[run.ID] = true
		}
		if peak, _, _, _ := fx.runner.limits(); peak != 1 {
			t.Fatalf("全域上限 1 不應被超過，實際尖峰 %d", peak)
		}
	})

	t.Run("global_and_personal_limits", func(t *testing.T) {
		fx := newSchedFixture(t, 3)
		fx.policies.setLimit(schedAlice, 2)
		fx.policies.setLimit(schedBob, 1)
		fx.addUser(t, schedAlice, "bot_alice")
		fx.addUser(t, schedBob, "bot_bob")
		for i := 1; i <= 3; i++ {
			aliceRoom := fx.createRoom(t, schedAlice, fmt.Sprintf("room-alice-%d", i))
			bobRoom := fx.createRoom(t, schedBob, fmt.Sprintf("room-bob-%d", i))
			fx.post(t, schedAlice, aliceRoom.ID, fmt.Sprintf("a%d", i), fmt.Sprintf("A%d", i))
			fx.post(t, schedBob, bobRoom.ID, fmt.Sprintf("b%d", i), fmt.Sprintf("B%d", i))
		}

		fx.scanUntilStarted(t, 3)
		fx.runner.waitStarted(t, 3)
		fx.assertNoNewRuns(t, 3)
		started := fx.runner.startedRuns()
		// 併發啟動的 goroutine 完成順序不固定，只驗證已派發的數量分佈。
		ownerCounts := map[string]int{}
		seen := map[string]bool{}
		for _, run := range started {
			ownerCounts[run.OwnerUserID]++
			seen[run.ID] = true
		}
		if ownerCounts[schedAlice] != 2 || ownerCounts[schedBob] != 1 {
			t.Fatalf("初始應派 alice 2 個、bob 1 個，實際 %v", ownerCounts)
		}
		var firstAlice, firstBob protocol.Run
		for _, run := range started {
			if run.OwnerUserID == schedAlice && firstAlice.ID == "" {
				firstAlice = run
			}
			if run.OwnerUserID == schedBob && firstBob.ID == "" {
				firstBob = run
			}
		}

		// 放行 alice 第一個：bob 已達個人上限 1，應補上 alice 的第三個。
		fx.runner.release(firstAlice.ID)
		fx.runner.waitInactive(t, firstAlice.ID)
		fx.scanUntilStarted(t, 4)
		fourth := fx.runner.startedRuns()[3]
		if fourth.OwnerUserID != schedAlice || seen[fourth.ID] {
			t.Fatalf("第四個應為 alice 的另一個 run，得到 %+v", fourth)
		}
		seen[fourth.ID] = true

		// 放行 bob 第一個：輪到 bob 補第二個。
		fx.runner.release(firstBob.ID)
		fx.runner.waitInactive(t, firstBob.ID)
		fx.scanUntilStarted(t, 5)
		fifth := fx.runner.startedRuns()[4]
		if fifth.OwnerUserID != schedBob || seen[fifth.ID] {
			t.Fatalf("第五個應為 bob 的另一個 run，得到 %+v", fifth)
		}

		peak, ownerPeak, _, _ := fx.runner.limits()
		if peak > 3 {
			t.Fatalf("全域上限 3 被超過，尖峰 %d", peak)
		}
		if ownerPeak[schedAlice] > 2 {
			t.Fatalf("alice 個人上限 2 被超過，尖峰 %d", ownerPeak[schedAlice])
		}
		if ownerPeak[schedBob] > 1 {
			t.Fatalf("bob 個人上限 1 被超過，尖峰 %d", ownerPeak[schedBob])
		}
		if ownerPeak[schedAlice] != 2 || ownerPeak[schedBob] != 1 {
			t.Fatalf("個人上限應被用到：alice=%d bob=%d", ownerPeak[schedAlice], ownerPeak[schedBob])
		}
	})
}

func TestSameBotRoomSerial(t *testing.T) {
	fx := newSchedFixture(t, 3)
	fx.policies.setLimit(schedAlice, 3)
	fx.addUser(t, schedAlice, "bot_alice")
	room1 := fx.createRoom(t, schedAlice, "room-1")
	room2 := fx.createRoom(t, schedAlice, "room-2")
	fx.post(t, schedAlice, room1.ID, "r1-a", "房間一第一則")
	fx.post(t, schedAlice, room1.ID, "r1-b", "房間一第二則")
	fx.post(t, schedAlice, room2.ID, "r2-a", "房間二第一則")

	fx.scanUntilStarted(t, 2)
	fx.runner.waitStarted(t, 2)
	fx.assertNoNewRuns(t, 2)

	started := fx.runner.startedRuns()
	var firstRoom1 protocol.Run
	for _, run := range started {
		if run.RoomID == room1.ID {
			firstRoom1 = run
		}
	}
	if firstRoom1.ID == "" {
		t.Fatalf("初始應有一個房間一的 run：%+v", started)
	}

	fx.runner.release(firstRoom1.ID)
	fx.runner.waitInactive(t, firstRoom1.ID)
	fx.scanUntilStarted(t, 3)
	third := fx.runner.startedRuns()[2]
	if third.RoomID != room1.ID || third.TriggerSeq != 2 {
		t.Fatalf("放行後應執行房間一的第二個 run，得到 %+v", third)
	}

	_, _, pairPeak, _ := fx.runner.limits()
	for key, peak := range pairPeak {
		if peak > 1 {
			t.Fatalf("同 (bot, room) %s 不可並行，尖峰 %d", key, peak)
		}
	}
	if pairPeak[room1.ID+"|bot_alice"] != 1 || pairPeak[room2.ID+"|bot_alice"] != 1 {
		t.Fatalf("兩個房間應各自執行過：%v", pairPeak)
	}
}

func TestPolicyOverrideWithoutRestart(t *testing.T) {
	fx := newSchedFixture(t, 6)
	fx.policies.setLimit(schedAlice, 1)
	fx.addUser(t, schedAlice, "bot_alice")
	for i := 1; i <= 3; i++ {
		room := fx.createRoom(t, schedAlice, fmt.Sprintf("room-policy-%d", i))
		fx.post(t, schedAlice, room.ID, fmt.Sprintf("p%d", i), fmt.Sprintf("P%d", i))
	}

	fx.scanUntilStarted(t, 1)
	fx.runner.waitStarted(t, 1)
	fx.assertNoNewRuns(t, 1)

	// 上調個人上限不需重啟，下一次補掃立即生效。
	fx.policies.setLimit(schedAlice, 2)
	fx.scanUntilStarted(t, 2)
	fx.runner.waitStarted(t, 2)
	fx.assertNoNewRuns(t, 2)

	// 下修上限不殺已跑 run，但停止增加超額。
	fx.policies.setLimit(schedAlice, 1)
	fx.assertNoNewRuns(t, 2)
	if active := fx.runner.activeCount(); active != 2 {
		t.Fatalf("下修政策不應中止已跑 run，執行中=%d", active)
	}

	started := fx.runner.startedRuns()
	fx.runner.release(started[0].ID)
	fx.runner.waitInactive(t, started[0].ID)
	fx.assertNoNewRuns(t, 2)
	if active := fx.runner.activeCount(); active != 1 {
		t.Fatalf("放行一個後執行中=%d，期望 1", active)
	}

	fx.runner.release(started[1].ID)
	fx.runner.waitInactive(t, started[1].ID)
	fx.scanUntilStarted(t, 3)
	if _, _, _, cancelled := fx.runner.limits(); cancelled != 0 {
		t.Fatalf("政策下修不應取消執行中的 run，取消數=%d", cancelled)
	}
}

type schedFakeMessages struct {
	rooms      []protocol.Room
	messages   map[string][]protocol.Message
	responders map[string][]string
}

func (m *schedFakeMessages) ListRooms(_ context.Context, p protocol.Principal) ([]protocol.Room, error) {
	rooms := []protocol.Room{}
	for _, room := range m.rooms {
		if room.OwnerID == p.UserID {
			rooms = append(rooms, room)
		}
	}
	return rooms, nil
}

func (m *schedFakeMessages) Since(_ context.Context, _, roomID string, after int64, limit int) ([]protocol.Message, error) {
	result := []protocol.Message{}
	for _, message := range m.messages[roomID] {
		if message.Seq > after {
			result = append(result, message)
			if limit > 0 && len(result) == limit {
				break
			}
		}
	}
	return result, nil
}

func (m *schedFakeMessages) Responders(_ context.Context, _, _, messageID string) ([]string, error) {
	return append([]string(nil), m.responders[messageID]...), nil
}

func (m *schedFakeMessages) GetRoom(context.Context, protocol.Principal, string) (protocol.Room, error) {
	return protocol.Room{}, errors.New("未實作")
}

func (m *schedFakeMessages) PostFinal(context.Context, string, string, string, string, string) (protocol.Message, error) {
	return protocol.Message{}, errors.New("未實作")
}

func (m *schedFakeMessages) FinalByRun(context.Context, string, string, string) (protocol.Message, error) {
	return protocol.Message{}, errors.New("未實作")
}

func TestNoRespondersStillAdvancesCursor(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "scheduler-cursor.db"), store.Options{})
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("db.Close: %v", err)
		}
	})
	if err := db.Migrate(ctx, []store.MigrationSet{orchestrator.Migrations()}); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	repo := orchestrator.NewRepository(db)
	users := newSchedUsers()
	users.add(schedAlice)
	policies := newSchedPolicies(2)
	runner := newControlledRunner()
	t.Cleanup(runner.releaseAll)

	roomID := "room_cursor"
	messages := &schedFakeMessages{
		rooms: []protocol.Room{{ID: roomID, OwnerID: schedAlice, Kind: "dm", LeadBotID: "bot_alice"}},
		messages: map[string][]protocol.Message{
			roomID: {
				{ID: "msg_1", OwnerUserID: schedAlice, RoomID: roomID, Seq: 1, AuthorKind: "bot"},
				{ID: "msg_2", OwnerUserID: schedAlice, RoomID: roomID, Seq: 2, AuthorKind: "user"},
				{ID: "msg_3", OwnerUserID: schedAlice, RoomID: roomID, Seq: 3, AuthorKind: "user"},
			},
		},
		responders: map[string][]string{
			"msg_1": {},
			"msg_2": {},
			"msg_3": {"bot_alice"},
		},
	}
	scheduler := orchestrator.NewScheduler(repo, messages, users, policies, runner, nil, orchestrator.SchedulerOptions{GlobalLimit: 2})
	t.Cleanup(func() {
		runner.releaseAll()
		closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = scheduler.Close(closeCtx)
	})

	if err := scheduler.Scan(ctx); err != nil {
		t.Fatalf("Scan: %v", err)
	}
	runner.waitStarted(t, 1)

	cursor, err := repo.Cursor(ctx, schedAlice, roomID)
	if err != nil {
		t.Fatalf("Cursor: %v", err)
	}
	if cursor != 3 {
		t.Fatalf("Responders 為空也應逐 seq 前進，游標=%d，期望 3", cursor)
	}
	runs, err := repo.ListRuns(ctx, schedAlice, roomID)
	if err != nil {
		t.Fatalf("ListRuns: %v", err)
	}
	if len(runs) != 1 {
		t.Fatalf("只有 msg_3 應建立 run，實際 %d 個", len(runs))
	}
	if runs[0].TriggerMessageID != "msg_3" || runs[0].TriggerSeq != 3 || runs[0].BotID != "bot_alice" {
		t.Fatalf("run 不符：%+v", runs[0])
	}

	if err := scheduler.Scan(ctx); err != nil {
		t.Fatalf("重掃: %v", err)
	}
	time.Sleep(20 * time.Millisecond)
	if runner.startedCount() != 1 {
		t.Fatalf("重掃不應新增 run，實際派發 %d", runner.startedCount())
	}
}

func TestRunWakesOnMessageEventAndClose(t *testing.T) {
	fx := newSchedFixtureWithOptions(t, orchestrator.SchedulerOptions{
		GlobalLimit:  2,
		ScanInterval: time.Hour,
	})
	fx.addUser(t, schedAlice, "bot_alice")
	room := fx.createRoom(t, schedAlice, "room-wake")

	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runDone := make(chan error, 1)
	go func() { runDone <- fx.scheduler.Run(runCtx) }()

	deadline := time.Now().Add(2 * time.Second)
	for {
		subscribed := false
		for _, sub := range fx.bus.Subscriptions() {
			if sub.Module == "orchestrator" && sub.Type == bus.MessageCreated {
				subscribed = true
			}
		}
		if subscribed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("等待排程器訂閱 message.created 逾時")
		}
		time.Sleep(time.Millisecond)
	}
	hasPolicySub := false
	for _, sub := range fx.bus.Subscriptions() {
		if sub.Module == "orchestrator" && sub.Type == bus.PolicyChanged {
			hasPolicySub = true
		}
	}
	if !hasPolicySub {
		t.Fatal("排程器應訂閱 policy.changed")
	}

	// 週期為一小時，只能靠 message.created 喚醒。
	fx.post(t, schedAlice, room.ID, "wake-1", "喚醒補掃")
	fx.runner.waitStarted(t, 1)

	closeCtx, closeCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer closeCancel()
	if err := fx.scheduler.Close(closeCtx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case err := <-runDone:
		if err != nil {
			t.Fatalf("Run 結束錯誤: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("等待 Run 結束逾時")
	}

	for _, sub := range fx.bus.Subscriptions() {
		if sub.Module == "orchestrator" {
			t.Fatalf("Close 後應移除 orchestrator 訂閱，殘留 %+v", sub)
		}
	}
}
