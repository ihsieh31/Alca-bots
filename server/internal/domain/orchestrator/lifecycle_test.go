package orchestrator_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/domain/contextpack"
	"github.com/ihsieh31/alca-bots/server/internal/domain/engine"
	"github.com/ihsieh31/alca-bots/server/internal/domain/orchestrator"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

const (
	testWorkspace = "workspace/v1"
	testBotID     = "bot_main"
)

type stubEngine struct {
	mu          sync.Mutex
	events      chan protocol.AttemptEvent
	waitResult  engine.Result
	waitErr     error
	startCount  atomic.Int32
	planCount   atomic.Int32
	stopCalls   atomic.Int32
	checkpoints atomic.Bool
	ensureErr   error
}

func (s *stubEngine) Plan(context.Context, protocol.Bot, protocol.User) (engine.EnginePlan, error) {
	s.planCount.Add(1)
	return engine.EnginePlan{Engine: "claude-code", Model: "claude-sonnet-4", Source: "own_claude_sub"}, nil
}

func (s *stubEngine) Start(context.Context, engine.RunSpec) (engine.Run, error) {
	s.startCount.Add(1)
	events := s.events
	if events == nil {
		events = make(chan protocol.AttemptEvent)
		close(events)
	}
	s.events = events
	return &stubRun{events: s.events, result: s.waitResult, err: s.waitErr}, nil
}

func (s *stubEngine) EnsureStopped(ctx context.Context, _ protocol.User, _, _ string) error {
	s.stopCalls.Add(1)
	if s.ensureErr != nil {
		return s.ensureErr
	}
	return nil
}

func (s *stubEngine) Checkpoint(context.Context, string, string, string, string) (string, bool, error) {
	if !s.checkpoints.Load() {
		return "", false, nil
	}
	return "sess_123", true, nil
}

type stubRun struct {
	events     chan protocol.AttemptEvent
	result     engine.Result
	err        error
	finished   chan struct{}
	interrupts atomic.Int32
}

func (r *stubRun) Events() <-chan protocol.AttemptEvent { return r.events }

func (r *stubRun) Interrupt() error {
	r.interrupts.Add(1)
	if r.events != nil {
		close(r.events)
	}
	return nil
}

func (r *stubRun) Wait() (engine.Result, error) {
	return r.result, r.err
}

type stubBuilder struct{}

func (stubBuilder) Build(context.Context, contextpack.BuildInput) (protocol.Snapshot, error) {
	return protocol.Snapshot{WorkspaceVersion: testWorkspace, BotVersion: "v1"}, nil
}

type stubUsers struct {
	mu       sync.Mutex
	users    map[string]protocol.User
	pending  []protocol.User
	finished []string
}

func newStubUsers() *stubUsers {
	return &stubUsers{users: map[string]protocol.User{
		ownerA: {ID: ownerA, State: "active", UnixUser: "alca-alice", UnixUID: 501},
		ownerB: {ID: ownerB, State: "active", UnixUser: "alca-bob", UnixUID: 502},
	}}
}

func (s *stubUsers) GetUser(_ context.Context, id string) (protocol.User, error) {
	user, ok := s.users[id]
	if !ok {
		return protocol.User{}, orchestrator.ErrNotFound
	}
	return user, nil
}

func (s *stubUsers) ActiveUsers(context.Context) ([]protocol.User, error) { return nil, nil }
func (s *stubUsers) Principal(_ context.Context, id string) (protocol.Principal, error) {
	return protocol.Principal{UserID: id}, nil
}
func (s *stubUsers) PendingDisables(context.Context) ([]protocol.User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]protocol.User(nil), s.pending...), nil
}
func (s *stubUsers) FinishDisable(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.finished = append(s.finished, id)
	return nil
}
func (s *stubUsers) finishCalls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.finished...)
}

type stubBots struct{}

func (stubBots) Get(_ context.Context, ownerID, botID string) (protocol.Bot, error) {
	return protocol.Bot{ID: botID, OwnerID: ownerID, Name: "main", EnginePref: "claude-code", CredentialPref: "claude-sub", Model: "claude-sonnet-4"}, nil
}

type stubMessages struct {
	mu       sync.Mutex
	finals   map[string]protocol.Message
	posts    []string
	postErr  error
	postHook func()
}

func (s *stubMessages) ListRooms(context.Context, protocol.Principal) ([]protocol.Room, error) {
	return nil, nil
}
func (s *stubMessages) Since(context.Context, string, string, int64, int) ([]protocol.Message, error) {
	return nil, nil
}
func (s *stubMessages) Responders(context.Context, string, string, string) ([]string, error) {
	return nil, nil
}
func (s *stubMessages) GetRoom(context.Context, protocol.Principal, string) (protocol.Room, error) {
	return protocol.Room{}, nil
}
func (s *stubMessages) PostFinal(_ context.Context, ownerID, roomID, runID, botID, text string) (protocol.Message, error) {
	if s.postHook != nil {
		s.postHook()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.posts = append(s.posts, text)
	if s.postErr != nil {
		return protocol.Message{}, s.postErr
	}
	key := ownerID + "|" + roomID + "|" + runID
	if message, ok := s.finals[key]; ok {
		return message, nil
	}
	message := protocol.Message{ID: "msg_final_" + runID, RunID: runID, Text: text}
	if s.finals == nil {
		s.finals = map[string]protocol.Message{}
	}
	s.finals[key] = message
	return message, nil
}
func (s *stubMessages) FinalByRun(_ context.Context, ownerID, roomID, runID string) (protocol.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	message, ok := s.finals[ownerID+"|"+roomID+"|"+runID]
	if !ok {
		return protocol.Message{}, orchestrator.ErrNotFound
	}
	return message, nil
}
func (s *stubMessages) postCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.posts)
}

type stubPolicies struct {
	mu      sync.Mutex
	records []protocol.UsageRecord
	err     error
}

func (s *stubPolicies) Effective(context.Context, string) (protocol.Policy, error) {
	return protocol.Policy{MaxConcurrentRuns: 2}, nil
}
func (s *stubPolicies) RecordUsage(_ context.Context, record protocol.UsageRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	s.records = append(s.records, record)
	return nil
}
func (s *stubPolicies) usageCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.records)
}

type lifecycleFixture struct {
	*fixture
	users    *stubUsers
	msgs     *stubMessages
	policies *stubPolicies
	engine   *stubEngine
	life     *orchestrator.Lifecycle
}

func newLifecycleFixture(t *testing.T) *lifecycleFixture {
	t.Helper()
	f := &lifecycleFixture{
		fixture:  newFixture(t),
		users:    newStubUsers(),
		msgs:     &stubMessages{},
		policies: &stubPolicies{},
		engine:   &stubEngine{events: make(chan protocol.AttemptEvent), waitResult: engine.Result{Status: "ok", FinalText: "done"}},
	}
	f.life = orchestrator.NewLifecycle(f.repo, f.users, stubBots{}, f.msgs, stubBuilder{}, f.engine, f.policies, nil)
	t.Cleanup(func() { _ = f.life.Close(context.Background()) })
	return f
}

func (f *lifecycleFixture) queuedRun(t *testing.T) protocol.Run {
	t.Helper()
	runs := f.trigger(t, ownerA, roomID, "msg_trigger", 1, testBotID)
	if len(runs) != 1 {
		t.Fatalf("預期 1 個 run，得到 %d", len(runs))
	}
	return runs[0]
}

func (f *lifecycleFixture) beginRunning(t *testing.T, run protocol.Run) orchestrator.Attempt {
	t.Helper()
	attempt, err := f.repo.BeginAttempt(f.ctx, run.OwnerUserID, run.ID, protocol.ResumeIntent{})
	if err != nil {
		t.Fatalf("BeginAttempt: %v", err)
	}
	if err := f.repo.Transition(f.ctx, run.OwnerUserID, run.ID, attempt.ID, protocol.RunQueued, protocol.RunStarting, ""); err != nil {
		t.Fatalf("Transition queued->starting: %v", err)
	}
	if err := f.repo.Transition(f.ctx, run.OwnerUserID, run.ID, attempt.ID, protocol.RunStarting, protocol.RunRunning, ""); err != nil {
		t.Fatalf("Transition starting->running: %v", err)
	}
	return attempt
}

func requireRunState(t *testing.T, f *lifecycleFixture, ownerID, runID string, want protocol.RunState) protocol.Run {
	t.Helper()
	run, err := f.repo.Get(f.ctx, ownerID, runID)
	if err != nil {
		t.Fatalf("Get(%s): %v", runID, err)
	}
	if run.State != want {
		t.Fatalf("run %s 狀態 %s，預期 %s", runID, run.State, want)
	}
	return run
}

func TestResumeKeepsSnapshotNewAttempt(t *testing.T) {
	f := newLifecycleFixture(t)
	run := f.queuedRun(t)
	attempt := f.beginRunning(t, run)
	if _, err := f.repo.SaveSnapshot(f.ctx, protocol.Snapshot{OwnerUserID: ownerA, RunID: run.ID, WorkspaceVersion: testWorkspace}); err != nil {
		t.Fatalf("SaveSnapshot: %v", err)
	}
	if err := f.repo.Transition(f.ctx, ownerA, run.ID, attempt.ID, protocol.RunRunning, protocol.RunInterrupted, "interrupted"); err != nil {
		t.Fatalf("Transition running->interrupted: %v", err)
	}
	f.engine.checkpoints.Store(true)
	before := f.countAttempts(t, ownerA, run.ID)

	updated, err := f.life.Resume(f.ctx, protocol.Principal{UserID: ownerA}, run.ID, protocol.ResumeIntent{
		ClientID: "resume_key_1", ExpectedAttemptID: attempt.ID,
	})
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if updated.State != protocol.RunQueued || f.countAttempts(t, ownerA, run.ID) != before+1 {
		t.Fatalf("續跑應開新 attempt 並回到 queued：%+v", updated)
	}
	snapshot, err := f.repo.Snapshot(f.ctx, ownerA, run.ID)
	if err != nil || snapshot.WorkspaceVersion != testWorkspace {
		t.Fatalf("快照應保留：%+v, %v", snapshot, err)
	}
	if _, err := f.life.Resume(f.ctx, protocol.Principal{UserID: ownerA}, run.ID, protocol.ResumeIntent{
		ClientID: "resume_key_1", ExpectedAttemptID: attempt.ID,
	}); err != nil {
		t.Fatalf("相同請求鍵重送應冪等：%v", err)
	}
	if f.countAttempts(t, ownerA, run.ID) != before+1 {
		t.Fatal("相同請求鍵不得再開 attempt")
	}
}

func TestResumeWithoutCheckpointNeedsConfirmation(t *testing.T) {
	f := newLifecycleFixture(t)
	run := f.queuedRun(t)
	attempt := f.beginRunning(t, run)
	if _, err := f.repo.SaveSnapshot(f.ctx, protocol.Snapshot{OwnerUserID: ownerA, RunID: run.ID, WorkspaceVersion: testWorkspace}); err != nil {
		t.Fatalf("SaveSnapshot: %v", err)
	}
	if err := f.repo.Transition(f.ctx, ownerA, run.ID, attempt.ID, protocol.RunRunning, protocol.RunInterrupted, "interrupted"); err != nil {
		t.Fatalf("Transition: %v", err)
	}
	_, err := f.life.Resume(f.ctx, protocol.Principal{UserID: ownerA}, run.ID, protocol.ResumeIntent{
		ClientID: "resume_key_2", ExpectedAttemptID: attempt.ID,
	})
	requireProtocolError(t, err, "resume_confirmation_required")
}

func TestFinalMessageBeforeCompletionRecovery(t *testing.T) {
	f := newLifecycleFixture(t)
	run := f.queuedRun(t)
	attempt := f.beginRunning(t, run)
	message, err := f.msgs.PostFinal(f.ctx, ownerA, roomID, run.ID, testBotID, "already posted")
	if err != nil {
		t.Fatalf("PostFinal: %v", err)
	}
	mustClaimFinal(t, f, run, attempt, "already posted")
	if err := f.life.Recover(f.ctx); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	updated := requireRunState(t, f, ownerA, run.ID, protocol.RunCompleted)
	if updated.FinalMessageID != message.ID || f.msgs.postCount() != 1 {
		t.Fatalf("應補上原訊息而不重貼：%+v, posts=%d", updated, f.msgs.postCount())
	}
}

func mustClaimFinal(t *testing.T, f *lifecycleFixture, run protocol.Run, attempt orchestrator.Attempt, text string) *lifecycleFixture {
	t.Helper()
	payload, err := json.Marshal(struct {
		Text string `json:"text"`
	}{Text: text})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	claimed, err := f.repo.ClaimFinal(f.ctx, attempt.ID, orchestrator.Finalization{
		OwnerUserID: ownerA, RunID: run.ID, RoomID: roomID, BotID: testBotID, Text: string(payload),
	})
	if err != nil || !claimed {
		t.Fatalf("ClaimFinal: claimed=%v, err=%v", claimed, err)
	}
	return f
}

func TestFinalIntentBeforeMessageRecovery(t *testing.T) {
	f := newLifecycleFixture(t)
	run := f.queuedRun(t)
	attempt := f.beginRunning(t, run)
	mustClaimFinal(t, f, run, attempt, "recovery text")
	if err := f.life.Recover(f.ctx); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	updated := requireRunState(t, f, ownerA, run.ID, protocol.RunCompleted)
	if f.msgs.postCount() != 1 || updated.FinalMessageID == "" {
		t.Fatalf("應以持久 finalization 補貼：%+v, posts=%d", updated, f.msgs.postCount())
	}
	if f.engine.stopCalls.Load() != 1 {
		t.Fatalf("先停止 worker 再貼最終回覆，stopCalls=%d", f.engine.stopCalls.Load())
	}
}

func TestCancelFinalRaceAndWaitForReap(t *testing.T) {
	f := newLifecycleFixture(t)
	run := f.queuedRun(t)
	attempt := f.beginRunning(t, run)
	claimed, err := f.repo.ClaimCancel(f.ctx, ownerA, run.ID)
	if err != nil || !claimed {
		t.Fatalf("ClaimCancel: claimed=%v, err=%v", claimed, err)
	}
	if _, err := f.life.Cancel(f.ctx, protocol.Principal{UserID: ownerA}, run.ID); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if f.msgs.postCount() != 0 {
		t.Fatal("cancel 先提交後不得貼最終回覆")
	}
	before := requireRunState(t, f, ownerA, run.ID, protocol.RunRunning)
	if before.CurrentAttemptID != attempt.ID {
		t.Fatalf("應保留目前 attempt：%+v", before)
	}
}

func TestStaleAttemptEventsIgnored(t *testing.T) {
	f := newLifecycleFixture(t)
	run := f.queuedRun(t)
	if _, err := f.repo.SaveSnapshot(f.ctx, protocol.Snapshot{OwnerUserID: ownerA, RunID: run.ID, WorkspaceVersion: testWorkspace}); err != nil {
		t.Fatalf("SaveSnapshot: %v", err)
	}
	staleAttempt, err := f.repo.BeginAttempt(f.ctx, ownerA, run.ID, protocol.ResumeIntent{})
	if err != nil {
		t.Fatalf("BeginAttempt: %v", err)
	}
	if err := f.repo.Transition(f.ctx, ownerA, run.ID, staleAttempt.ID, protocol.RunQueued, protocol.RunStarting, ""); err != nil {
		t.Fatalf("Transition: %v", err)
	}
	if err := f.repo.Transition(f.ctx, ownerA, run.ID, staleAttempt.ID, protocol.RunStarting, protocol.RunInterrupted, "stale"); err != nil {
		t.Fatalf("Transition: %v", err)
	}
	if _, err := f.repo.BeginAttempt(f.ctx, ownerA, run.ID, protocol.ResumeIntent{ClientID: "resume_stale", ExpectedAttemptID: staleAttempt.ID, AllowFreshAttempt: true}); err != nil {
		t.Fatalf("reserve fresh attempt: %v", err)
	}
	f.engine.events = make(chan protocol.AttemptEvent, 3)
	f.engine.events <- protocol.AttemptEvent{RunID: run.ID, AttemptID: staleAttempt.ID + "_old", Seq: 1, Event: protocol.EngineEvent{Type: "text.done", Text: "old"}}
	close(f.engine.events)
	if err := f.life.Execute(f.ctx, run); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if f.msgs.postCount() != 1 {
		t.Fatalf("舊 attempt 事件不得覆寫目前回覆，posts=%d", f.msgs.postCount())
	}
	requireRunState(t, f, ownerA, run.ID, protocol.RunCompleted)
}

func TestRecoverWaitsForWorkerStop(t *testing.T) {
	f := newLifecycleFixture(t)
	run := f.queuedRun(t)
	f.beginRunning(t, run)
	f.engine.ensureErr = &protocol.Error{Code: "worker_unavailable", MessageKey: "errors.worker_unavailable"}
	err := f.life.Recover(f.ctx)
	requireProtocolError(t, err, "worker_unavailable")
	requireRunState(t, f, ownerA, run.ID, protocol.RunRunning)
}

func TestDisableCancelsBeforeHelperStop(t *testing.T) {
	f := newLifecycleFixture(t)
	run := f.queuedRun(t)
	f.beginRunning(t, run)
	f.users.mu.Lock()
	user := f.users.users[ownerA]
	user.State = "disabled"
	f.users.users[ownerA] = user
	f.users.pending = []protocol.User{user}
	f.users.mu.Unlock()
	if err := f.life.Recover(f.ctx); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	requireRunState(t, f, ownerA, run.ID, protocol.RunInterrupted)
	calls := f.users.finishCalls()
	if len(calls) != 1 || calls[0] != ownerA || f.engine.stopCalls.Load() != 1 {
		t.Fatalf("應先取消 run 再 FinishDisable：calls=%v, stop=%d", calls, f.engine.stopCalls.Load())
	}
}

func TestUsageRecoveryExactlyOnce(t *testing.T) {
	f := newLifecycleFixture(t)
	run := f.queuedRun(t)
	attempt := f.beginRunning(t, run)
	receipt := protocol.UsageRecord{ReceiptID: "rcp_usage_" + attempt.ID, UserID: ownerA, BotID: testBotID, Source: "own_claude_sub", Model: "claude-sonnet-4", Runs: 1, RunSeconds: 7}
	if err := f.repo.RecordAttemptResult(f.ctx, ownerA, run.ID, attempt.ID, receipt); err != nil {
		t.Fatalf("RecordAttemptResult: %v", err)
	}
	if err := f.life.Recover(f.ctx); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if err := f.life.Recover(f.ctx); err != nil {
		t.Fatalf("第二次 Recover: %v", err)
	}
	if f.policies.usageCount() != 1 {
		t.Fatalf("收據應只記一次，得到 %d", f.policies.usageCount())
	}
}

func TestExecuteSuccessWithUsageReceipt(t *testing.T) {
	f := newLifecycleFixture(t)
	run := f.queuedRun(t)
	if err := f.life.Execute(f.ctx, run); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if f.engine.startCount.Load() != 1 || f.msgs.postCount() != 1 || f.policies.usageCount() != 1 {
		t.Fatalf("Execute 應啟動、貼文並記用量：start=%d posts=%d usage=%d",
			f.engine.startCount.Load(), f.msgs.postCount(), f.policies.usageCount())
	}
	requireRunState(t, f, ownerA, run.ID, protocol.RunCompleted)
}

func TestCancelQueuedDoesNotStartWorker(t *testing.T) {
	f := newLifecycleFixture(t)
	run := f.queuedRun(t)
	if _, err := f.life.Cancel(f.ctx, protocol.Principal{UserID: ownerA}, run.ID); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if f.engine.startCount.Load() != 0 || f.engine.stopCalls.Load() != 0 {
		t.Fatalf("queued 取消不得啟 worker：start=%d stop=%d", f.engine.startCount.Load(), f.engine.stopCalls.Load())
	}
	requireRunState(t, f, ownerA, run.ID, protocol.RunCancelled)
}

func TestOwnsRunCrossOwnerNotFound(t *testing.T) {
	f := newLifecycleFixture(t)
	run := f.queuedRun(t)
	err := f.life.OwnsRun(f.ctx, protocol.Principal{UserID: ownerB}, run.ID)
	requireProtocolError(t, err, "not_found")
}

func TestExecuteFailureMapsFailed(t *testing.T) {
	f := newLifecycleFixture(t)
	run := f.queuedRun(t)
	f.engine.waitErr = errors.New("boom")
	if err := f.life.Execute(f.ctx, run); err == nil {
		t.Fatal("預期 Execute 回錯")
	}
	requireRunState(t, f, ownerA, run.ID, protocol.RunFailed)
}

func TestRecoverCompletedRunSkipsWorker(t *testing.T) {
	f := newLifecycleFixture(t)
	run := f.queuedRun(t)
	attempt := f.beginRunning(t, run)
	mustClaimFinal(t, f, run, attempt, "done")
	message, err := f.msgs.PostFinal(f.ctx, ownerA, roomID, run.ID, testBotID, "done")
	if err != nil {
		t.Fatalf("PostFinal: %v", err)
	}
	if err := f.repo.CompleteFinal(f.ctx, ownerA, run.ID, message.ID); err != nil {
		t.Fatalf("CompleteFinal: %v", err)
	}
	if err := f.life.Recover(f.ctx); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if f.engine.stopCalls.Load() != 0 {
		t.Fatalf("已完成 run 不應呼叫 EnsureStopped：%d", f.engine.stopCalls.Load())
	}
}

func TestGetRunCrossOwnerNotFound(t *testing.T) {
	fixture := newLifecycleFixture(t)
	run := fixture.queuedRun(t)
	got, err := fixture.life.GetRun(fixture.ctx, protocol.Principal{UserID: ownerA}, run.ID)
	if err != nil || got.ID != run.ID {
		t.Fatalf("GetRun(本人)=%+v, err=%v", got, err)
	}
	_, err = fixture.life.GetRun(fixture.ctx, protocol.Principal{UserID: ownerB}, run.ID)
	requireProtocolError(t, err, "not_found")
}

type cancelBlockingEngine struct {
	stubEngine
	started chan struct{}
	stopped chan struct{}
	once    sync.Once
}

func (e *cancelBlockingEngine) Start(context.Context, engine.RunSpec) (engine.Run, error) {
	close(e.started)
	return e, nil
}

func (e *cancelBlockingEngine) Events() <-chan protocol.AttemptEvent { return nil }

func (e *cancelBlockingEngine) Wait() (engine.Result, error) {
	<-e.stopped
	return engine.Result{Status: "completed", FinalText: "late result"}, nil
}

func (e *cancelBlockingEngine) Interrupt() error {
	e.once.Do(func() { close(e.stopped) })
	return nil
}

func (e *cancelBlockingEngine) EnsureStopped(context.Context, protocol.User, string, string) error {
	return e.Interrupt()
}

func TestCancelInterruptsActiveWorkerWithoutWaitingForFinal(t *testing.T) {
	f := newLifecycleFixture(t)
	engine := &cancelBlockingEngine{started: make(chan struct{}), stopped: make(chan struct{})}
	life := orchestrator.NewLifecycle(f.repo, f.users, stubBots{}, f.msgs, stubBuilder{}, engine, f.policies, nil)
	t.Cleanup(func() { _ = life.Close(context.Background()) })
	t.Cleanup(func() { _ = engine.Interrupt() })
	run := f.queuedRun(t)
	ctx, cancel := context.WithTimeout(f.ctx, 3*time.Second)
	defer cancel()
	executed := make(chan error, 1)
	go func() { executed <- life.Execute(ctx, run) }()
	select {
	case <-engine.started:
	case <-ctx.Done():
		t.Fatal("engine did not start")
	}
	cancelled := make(chan error, 1)
	go func() { _, err := life.Cancel(ctx, protocol.Principal{UserID: ownerA}, run.ID); cancelled <- err }()
	select {
	case err := <-cancelled:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("cancel waited for the active engine to finish")
	}
	if err := <-executed; err != nil {
		t.Fatal(err)
	}
	requireRunState(t, f, ownerA, run.ID, protocol.RunCancelled)
	if f.msgs.postCount() != 0 {
		t.Fatal("late result published after cancellation")
	}
}
