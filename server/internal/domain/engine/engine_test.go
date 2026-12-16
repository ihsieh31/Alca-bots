package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/domain/engine"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/host"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/vault"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

type fakeSecret struct {
	mu     sync.Mutex
	value  []byte
	zeroed bool
	useErr error
}

func (s *fakeSecret) Use(fn func([]byte) error) error {
	s.mu.Lock()
	if s.zeroed {
		s.mu.Unlock()
		return errors.New("secret 已清除")
	}
	value := append([]byte(nil), s.value...)
	err := s.useErr
	s.mu.Unlock()
	if err != nil {
		return err
	}
	return fn(value)
}

func (s *fakeSecret) Zero() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.value {
		s.value[i] = 0
	}
	s.zeroed = true
}

func (s *fakeSecret) isZeroed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.zeroed
}

type resolveCall struct {
	ownerID      string
	runID        string
	credentialID string
}

type markExpiredCall struct {
	ownerID      string
	credentialID string
}

type fakeCreds struct {
	mu               sync.Mutex
	available        []protocol.Credential
	availableErr     error
	secret           vault.Secret
	resolveErr       error
	resolveCalls     []resolveCall
	markExpiredCalls []markExpiredCall
	markExpiredErr   error
}

func (f *fakeCreds) Available(_ context.Context, _ string) ([]protocol.Credential, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.availableErr != nil {
		return nil, f.availableErr
	}
	return append([]protocol.Credential(nil), f.available...), nil
}

func (f *fakeCreds) ResolveForRun(_ context.Context, ownerID, runID, credentialID string) (vault.Secret, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resolveCalls = append(f.resolveCalls, resolveCall{ownerID: ownerID, runID: runID, credentialID: credentialID})
	if f.resolveErr != nil {
		return nil, f.resolveErr
	}
	return f.secret, nil
}

func (f *fakeCreds) MarkExpired(_ context.Context, ownerID, credentialID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.markExpiredCalls = append(f.markExpiredCalls, markExpiredCall{ownerID: ownerID, credentialID: credentialID})
	return f.markExpiredErr
}

func (f *fakeCreds) resolved() []resolveCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]resolveCall(nil), f.resolveCalls...)
}

func (f *fakeCreds) expired() []markExpiredCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]markExpiredCall(nil), f.markExpiredCalls...)
}

type fakePolicies struct {
	mu     sync.Mutex
	policy protocol.Policy
	err    error
}

func (f *fakePolicies) Effective(_ context.Context, _ string) (protocol.Policy, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return protocol.Policy{}, f.err
	}
	return f.policy, nil
}

func (f *fakePolicies) setPolicy(policy protocol.Policy) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.policy = policy
}

type fakeIdentities struct {
	mu         sync.Mutex
	identities map[string]host.WorkerIdentity
	err        error
	calls      []string
}

func (f *fakeIdentities) WorkerIdentity(_ context.Context, userID string) (host.WorkerIdentity, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, userID)
	if f.err != nil {
		return host.WorkerIdentity{}, f.err
	}
	identity, ok := f.identities[userID]
	if !ok {
		return host.WorkerIdentity{}, errors.New("找不到成員")
	}
	return identity, nil
}

func (f *fakeIdentities) set(userID string, identity host.WorkerIdentity) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.identities[userID] = identity
}

func (f *fakeIdentities) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

type stopAttemptCall struct {
	identity  host.WorkerIdentity
	runID     string
	attemptID string
}

type fakeWorkers struct {
	mu             sync.Mutex
	spawnFunc      func(context.Context, host.SpawnSpec) (host.Process, error)
	spawnErr       error
	spawnSpecs     []host.SpawnSpec
	liveTokens     [][]byte
	tokenCopies    [][]byte
	statusCalls    int
	statusMembers  []host.WorkerIdentity
	activeAttempts []string
	statusErr      error
	stopCalls      []stopAttemptCall
	stopErr        error
}

func (f *fakeWorkers) Spawn(ctx context.Context, spec host.SpawnSpec) (host.Process, error) {
	f.mu.Lock()
	f.spawnSpecs = append(f.spawnSpecs, spec)
	f.liveTokens = append(f.liveTokens, spec.Token)
	f.tokenCopies = append(f.tokenCopies, append([]byte(nil), spec.Token...))
	spawnFunc := f.spawnFunc
	spawnErr := f.spawnErr
	f.mu.Unlock()
	if spawnErr != nil {
		return nil, spawnErr
	}
	if spawnFunc != nil {
		return spawnFunc(ctx, spec)
	}
	return nil, &protocol.Error{Code: "worker_unavailable", MessageKey: "errors.worker_unavailable"}
}

func (f *fakeWorkers) Status(_ context.Context, identity host.WorkerIdentity) (host.WorkerStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.statusCalls++
	f.statusMembers = append(f.statusMembers, identity)
	if f.statusErr != nil {
		return host.WorkerStatus{}, f.statusErr
	}
	return host.WorkerStatus{ActiveAttemptIDs: append([]string(nil), f.activeAttempts...)}, nil
}

func (f *fakeWorkers) StopAttempt(_ context.Context, identity host.WorkerIdentity, runID, attemptID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopCalls = append(f.stopCalls, stopAttemptCall{identity: identity, runID: runID, attemptID: attemptID})
	return f.stopErr
}

func (f *fakeWorkers) snapshot() ([]host.SpawnSpec, [][]byte, [][]byte, int, []stopAttemptCall) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]host.SpawnSpec(nil), f.spawnSpecs...),
		append([][]byte(nil), f.liveTokens...),
		append([][]byte(nil), f.tokenCopies...),
		f.statusCalls,
		append([]stopAttemptCall(nil), f.stopCalls...)
}

func (f *fakeWorkers) statuses() []host.WorkerIdentity {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]host.WorkerIdentity(nil), f.statusMembers...)
}

type fakeProcess struct {
	out      chan json.RawMessage
	done     chan struct{}
	doneOnce sync.Once

	mu             sync.Mutex
	cancelCalls    int
	waitCalls      int
	cancelDeadline time.Duration
	cancelErr      error
	waitErr        error
}

func newFakeProcess() *fakeProcess {
	return &fakeProcess{
		out:  make(chan json.RawMessage, 64),
		done: make(chan struct{}),
	}
}

func (p *fakeProcess) Output() <-chan json.RawMessage {
	return p.out
}

func (p *fakeProcess) send(lines ...string) {
	for _, line := range lines {
		p.out <- json.RawMessage(line)
	}
}

func (p *fakeProcess) closeOutput() {
	close(p.out)
	p.doneOnce.Do(func() { close(p.done) })
}

func (p *fakeProcess) Cancel(ctx context.Context) error {
	p.mu.Lock()
	p.cancelCalls++
	if deadline, ok := ctx.Deadline(); ok {
		p.cancelDeadline = time.Until(deadline)
	}
	err := p.cancelErr
	p.mu.Unlock()
	p.doneOnce.Do(func() { close(p.done) })
	return err
}

func (p *fakeProcess) Wait(ctx context.Context) error {
	p.mu.Lock()
	p.waitCalls++
	err := p.waitErr
	p.mu.Unlock()
	select {
	case <-p.done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *fakeProcess) stats() (int, int, time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.cancelCalls, p.waitCalls, p.cancelDeadline
}

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock(start time.Time) *fakeClock {
	return &fakeClock{now: start}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(duration time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(duration)
	c.mu.Unlock()
}

type harness struct {
	db         *store.DB
	creds      *fakeCreds
	policies   *fakePolicies
	workers    *fakeWorkers
	identities *fakeIdentities
	service    *engine.Service
}

const testDataRoot = "/Users/Shared/AlcaData"

func newHarness(t *testing.T) *harness {
	return newHarnessWithOptions(t, engine.Options{})
}

func newHarnessWithOptions(t *testing.T, opts engine.Options) *harness {
	t.Helper()
	if opts.Workspaces == nil {
		opts.Workspaces = testWorkspaces{}
	}
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "alca.sqlite"), store.Options{})
	if err != nil {
		t.Fatalf("開啟資料庫: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(ctx, []store.MigrationSet{engine.Migrations()}); err != nil {
		t.Fatalf("執行 migration: %v", err)
	}
	creds := &fakeCreds{secret: &fakeSecret{value: []byte("test-token")}}
	policies := &fakePolicies{policy: defaultPolicy()}
	workers := &fakeWorkers{}
	identities := &fakeIdentities{identities: map[string]host.WorkerIdentity{}}
	user := defaultUser()
	identity, err := host.WorkerIdentityFor(testDataRoot, user.ID, user.UnixUser, user.UnixUID)
	if err != nil {
		t.Fatalf("建立預設 worker 身分: %v", err)
	}
	identities.set(user.ID, identity)
	return &harness{
		db:         db,
		creds:      creds,
		policies:   policies,
		workers:    workers,
		identities: identities,
		service:    engine.New(db, creds, policies, workers, identities, opts),
	}
}

func defaultPolicy() protocol.Policy {
	return protocol.Policy{
		AllowedSources:    []string{"own_claude_sub"},
		AllowedModels:     []string{"claude-*"},
		MaxConcurrentRuns: 2,
		RunLimits:         protocol.RunLimits{MaxMinutes: 30, MaxToolCalls: 200},
	}
}

func defaultUser() protocol.User {
	return protocol.User{
		ID:          "usr_alice",
		Name:        "alice",
		DisplayName: "Alice",
		Role:        "member",
		UnixUser:    "alca-alice",
		UnixUID:     501,
		State:       "active",
	}
}

func defaultBot() protocol.Bot {
	return protocol.Bot{
		ID:                 "bot_main",
		OwnerID:            "usr_alice",
		Name:               "主 bot",
		Kind:               "main",
		Model:              "claude-sonnet-4-5",
		EnginePref:         "claude-code",
		CredentialPref:     "claude-sub",
		InstructionVersion: "m1",
	}
}

func defaultSpec(user protocol.User, bot protocol.Bot, runID, attemptID string) engine.RunSpec {
	return engine.RunSpec{
		Owner:     user,
		Bot:       bot,
		RoomID:    "room_main",
		RunID:     runID,
		AttemptID: attemptID,
		Snapshot: protocol.Snapshot{
			ID:                 "snap_" + runID,
			OwnerUserID:        user.ID,
			RunID:              runID,
			WorkspaceVersion:   "ws_v1",
			InstructionVersion: "m1",
			Bundle: protocol.Bundle{
				InstructionFiles: map[string][]byte{"CLAUDE.md": []byte("規則")},
				AppendPrompt:     "append",
				Input:            []protocol.InputPart{{Kind: "text", Text: "你好"}},
			},
		},
		Plan: engine.EnginePlan{
			Engine:       "claude-code",
			Model:        bot.Model,
			CredentialID: "cred_alice",
			Source:       "own_claude_sub",
		},
	}
}

func collectEvents(run engine.Run) []protocol.AttemptEvent {
	var events []protocol.AttemptEvent
	for event := range run.Events() {
		events = append(events, event)
	}
	return events
}

func waitEvent(t *testing.T, ch <-chan protocol.AttemptEvent, match func(protocol.EngineEvent) bool) protocol.AttemptEvent {
	t.Helper()
	timeout := time.After(2 * time.Second)
	for {
		select {
		case event, ok := <-ch:
			if !ok {
				t.Fatalf("事件通道在符合條件前關閉")
			}
			if match(event.Event) {
				return event
			}
		case <-timeout:
			t.Fatalf("等待事件逾時")
		}
	}
}

func assertProtocolError(t *testing.T, err error, code string) *protocol.Error {
	t.Helper()
	var protoErr *protocol.Error
	if !errors.As(err, &protoErr) || protoErr == nil {
		t.Fatalf("錯誤類型 = %T (%v)，預期 protocol.Error", err, err)
	}
	if protoErr.Code != code {
		t.Fatalf("錯誤代碼 = %q，預期 %q", protoErr.Code, code)
	}
	if protoErr.MessageKey == "" {
		t.Fatalf("錯誤缺少 message_key: %+v", protoErr)
	}
	return protoErr
}

func allZero(data []byte) bool {
	for _, b := range data {
		if b != 0 {
			return false
		}
	}
	return true
}

func TestPlanRespectsSourceAndModel(t *testing.T) {
	ctx := context.Background()
	user := defaultUser()
	bot := defaultBot()
	activeCredential := protocol.Credential{ID: "cred_alice", UserID: user.ID, Kind: "claude_sub", Status: "active"}

	t.Run("允許本人訂閱與符合政策的模型", func(t *testing.T) {
		h := newHarness(t)
		h.creds.available = []protocol.Credential{activeCredential}
		plan, err := h.service.Plan(ctx, bot, user)
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		want := engine.EnginePlan{
			Engine:       "claude-code",
			Model:        "claude-sonnet-4-5",
			CredentialID: "cred_alice",
			Source:       "own_claude_sub",
		}
		if plan != want {
			t.Fatalf("plan = %+v，預期 %+v", plan, want)
		}
	})

	t.Run("政策不允許本人訂閱來源", func(t *testing.T) {
		h := newHarness(t)
		policy := defaultPolicy()
		policy.AllowedSources = []string{"org_shared"}
		h.policies.setPolicy(policy)
		h.creds.available = []protocol.Credential{activeCredential}
		_, err := h.service.Plan(ctx, bot, user)
		protoErr := assertProtocolError(t, err, "no_engine_available")
		if protoErr.MessageKey != "errors.no_engine_available" {
			t.Fatalf("message_key = %q", protoErr.MessageKey)
		}
		if strings.TrimSpace(protoErr.Detail["message"]) == "" {
			t.Fatalf("缺少缺什麼、該找誰的說明: %+v", protoErr.Detail)
		}
	})

	t.Run("政策不允許模型", func(t *testing.T) {
		h := newHarness(t)
		policy := defaultPolicy()
		policy.AllowedModels = []string{"gpt-*"}
		h.policies.setPolicy(policy)
		h.creds.available = []protocol.Credential{activeCredential}
		_, err := h.service.Plan(ctx, bot, user)
		assertProtocolError(t, err, "no_engine_available")
	})

	t.Run("沒有 active 的 Claude 訂閱憑證", func(t *testing.T) {
		h := newHarness(t)
		h.creds.available = []protocol.Credential{
			{ID: "cred_expired", UserID: user.ID, Kind: "claude_sub", Status: "expired"},
		}
		_, err := h.service.Plan(ctx, bot, user)
		assertProtocolError(t, err, "no_engine_available")
	})

	t.Run("不採用別人的憑證", func(t *testing.T) {
		h := newHarness(t)
		h.creds.available = []protocol.Credential{
			{ID: "cred_bob", UserID: "usr_bob", Kind: "claude_sub", Status: "active"},
		}
		_, err := h.service.Plan(ctx, bot, user)
		assertProtocolError(t, err, "no_engine_available")
	})

	t.Run("不支援的引擎偏好", func(t *testing.T) {
		h := newHarness(t)
		h.creds.available = []protocol.Credential{activeCredential}
		codexBot := bot
		codexBot.EnginePref = "codex"
		_, err := h.service.Plan(ctx, codexBot, user)
		assertProtocolError(t, err, "no_engine_available")
	})

	t.Run("不支援的憑證偏好", func(t *testing.T) {
		h := newHarness(t)
		h.creds.available = []protocol.Credential{activeCredential}
		sharedBot := bot
		sharedBot.CredentialPref = "org_shared"
		_, err := h.service.Plan(ctx, sharedBot, user)
		assertProtocolError(t, err, "no_engine_available")
	})
}

func TestStartNeverFallsBackFromWorker(t *testing.T) {
	ctx := context.Background()
	user := defaultUser()
	bot := defaultBot()

	t.Run("worker 啟動失敗時回錯誤且清零 token", func(t *testing.T) {
		h := newHarness(t)
		token := []byte("claude-oauth-token-請勿外洩")
		secret := &fakeSecret{value: append([]byte(nil), token...)}
		h.creds.secret = secret
		h.workers.spawnErr = &protocol.Error{Code: "worker_unavailable", MessageKey: "errors.worker_unavailable"}
		spec := defaultSpec(user, bot, "run_1", "att_1")
		spec.ResumeRef = "sess_prev"
		spec.Snapshot.WorkspaceVersion = "ws_v7"

		_, err := h.service.Start(ctx, spec)
		assertProtocolError(t, err, "worker_unavailable")

		spawnSpecs, liveTokens, tokenCopies, statusCalls, stopCalls := h.workers.snapshot()
		if len(spawnSpecs) != 1 {
			t.Fatalf("Spawn 次數 = %d，預期 1", len(spawnSpecs))
		}
		if statusCalls != 0 || len(stopCalls) != 0 {
			t.Fatalf("不得改走其他 worker 路徑: status=%d stop=%d", statusCalls, len(stopCalls))
		}
		if !secret.isZeroed() {
			t.Fatalf("ResolveForRun 的 secret 未 Zero")
		}
		if !allZero(liveTokens[0]) {
			t.Fatalf("傳給 Spawn 的 token 未清零")
		}
		if string(tokenCopies[0]) != string(token) {
			t.Fatalf("傳給 worker 的 token 內容不正確")
		}

		got := spawnSpecs[0]
		wantMember, err := host.WorkerIdentityFor(testDataRoot, user.ID, user.UnixUser, user.UnixUID)
		if err != nil {
			t.Fatalf("建立預期 worker 身分: %v", err)
		}
		if got.Member != wantMember {
			t.Fatalf("Member = %+v，預期 %+v（含家目錄）", got.Member, wantMember)
		}
		if wantMember.Home != filepath.Join(testDataRoot, "homes", "alice") {
			t.Fatalf("家目錄 = %q，預期 ALCA_DATA/homes/<name>", wantMember.Home)
		}
		if got.RunID != spec.RunID || got.AttemptID != spec.AttemptID ||
			got.InputSnapshotID != spec.Snapshot.ID || got.WorkspaceVersion != spec.Snapshot.WorkspaceVersion ||
			got.ResumeRef != spec.ResumeRef || got.Model != spec.Plan.Model {
			t.Fatalf("SpawnSpec = %+v", got)
		}
		resolved := h.creds.resolved()
		if len(resolved) != 1 || resolved[0].ownerID != user.ID || resolved[0].runID != spec.RunID || resolved[0].credentialID != spec.Plan.CredentialID {
			t.Fatalf("ResolveForRun 呼叫 = %+v", resolved)
		}
	})

	t.Run("成功啟動後 token 與 secret 立即清零", func(t *testing.T) {
		h := newHarness(t)
		secret := &fakeSecret{value: []byte("claude-oauth-token")}
		h.creds.secret = secret
		proc := newFakeProcess()
		h.workers.spawnFunc = func(context.Context, host.SpawnSpec) (host.Process, error) {
			return proc, nil
		}
		run, err := h.service.Start(ctx, defaultSpec(user, bot, "run_2", "att_2"))
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		_, liveTokens, _, _, _ := h.workers.snapshot()
		if !allZero(liveTokens[0]) || !secret.isZeroed() {
			t.Fatalf("token/secret 未在啟動後清零")
		}
		if err := run.Interrupt(); err != nil {
			t.Fatalf("Interrupt: %v", err)
		}
		collectEvents(run)
		if _, err := run.Wait(); err != nil {
			t.Fatalf("Wait: %v", err)
		}
	})

	t.Run("非 active 成員不得啟動", func(t *testing.T) {
		h := newHarness(t)
		inactive := user
		inactive.State = "disabled"
		_, err := h.service.Start(ctx, defaultSpec(inactive, bot, "run_3", "att_3"))
		assertProtocolError(t, err, "worker_unavailable")
		spawnSpecs, _, _, _, _ := h.workers.snapshot()
		if len(spawnSpecs) != 0 || len(h.creds.resolved()) != 0 {
			t.Fatalf("非 active 成員不應取 token 或呼叫 Spawn")
		}
	})
}

func TestStartRequiresCompleteWorkerIdentity(t *testing.T) {
	ctx := context.Background()
	user := defaultUser()
	bot := defaultBot()

	t.Run("provider 缺少家目錄時拒絕且不取 token 或啟動", func(t *testing.T) {
		h := newHarness(t)
		h.identities.set(user.ID, host.WorkerIdentity{
			UserID: user.ID,
			Name:   user.UnixUser,
			UID:    user.UnixUID,
		})
		_, err := h.service.Start(ctx, defaultSpec(user, bot, "run_identity", "att_identity"))
		protoErr := assertProtocolError(t, err, "invalid_request")
		if protoErr.MessageKey != "errors.invalid_worker_identity" {
			t.Fatalf("message_key = %q", protoErr.MessageKey)
		}
		spawnSpecs, _, _, _, _ := h.workers.snapshot()
		if len(spawnSpecs) != 0 || len(h.creds.resolved()) != 0 {
			t.Fatalf("身分不完整時不應取 token 或呼叫 Spawn")
		}
	})

	t.Run("provider 失敗時不退回其他身分", func(t *testing.T) {
		h := newHarness(t)
		h.identities.err = errors.New("identity 暫時不可用")
		_, err := h.service.Start(ctx, defaultSpec(user, bot, "run_identity", "att_identity"))
		protoErr := assertProtocolError(t, err, "invalid_request")
		if protoErr.MessageKey != "errors.invalid_worker_identity" {
			t.Fatalf("message_key = %q", protoErr.MessageKey)
		}
		spawnSpecs, _, _, _, _ := h.workers.snapshot()
		if len(spawnSpecs) != 0 || len(h.creds.resolved()) != 0 {
			t.Fatalf("provider 失敗時不應取 token 或呼叫 Spawn")
		}
	})

	t.Run("provider 回傳不同 uid 時拒絕", func(t *testing.T) {
		h := newHarness(t)
		h.identities.set(user.ID, host.WorkerIdentity{
			UserID: user.ID,
			Name:   user.UnixUser,
			Home:   filepath.Join(testDataRoot, "homes", "alice"),
			UID:    user.UnixUID + 1,
		})
		_, err := h.service.Start(ctx, defaultSpec(user, bot, "run_identity", "att_identity"))
		assertProtocolError(t, err, "invalid_request")
		spawnSpecs, _, _, _, _ := h.workers.snapshot()
		if len(spawnSpecs) != 0 {
			t.Fatalf("uid 不一致時不應呼叫 Spawn")
		}
	})

	t.Run("provider 回傳不同 unix 名稱時拒絕", func(t *testing.T) {
		h := newHarness(t)
		h.identities.set(user.ID, host.WorkerIdentity{
			UserID: user.ID,
			Name:   "alca-bob",
			Home:   filepath.Join(testDataRoot, "homes", "bob"),
			UID:    user.UnixUID,
		})
		_, err := h.service.Start(ctx, defaultSpec(user, bot, "run_identity", "att_identity"))
		assertProtocolError(t, err, "invalid_request")
		spawnSpecs, _, _, _, _ := h.workers.snapshot()
		if len(spawnSpecs) != 0 {
			t.Fatalf("unix 名稱不一致時不應呼叫 Spawn")
		}
	})

	t.Run("provider 回傳相對家目錄時拒絕", func(t *testing.T) {
		h := newHarness(t)
		h.identities.set(user.ID, host.WorkerIdentity{
			UserID: user.ID,
			Name:   user.UnixUser,
			Home:   "homes/alice",
			UID:    user.UnixUID,
		})
		_, err := h.service.Start(ctx, defaultSpec(user, bot, "run_identity", "att_identity"))
		assertProtocolError(t, err, "invalid_request")
		spawnSpecs, _, _, _, _ := h.workers.snapshot()
		if len(spawnSpecs) != 0 {
			t.Fatalf("相對家目錄時不應呼叫 Spawn")
		}
	})
}

func TestCheckpointCannotCrossRun(t *testing.T) {
	ctx := context.Background()
	user := defaultUser()
	bot := defaultBot()
	h := newHarness(t)

	proc1 := newFakeProcess()
	proc1.send(
		`{"type":"system","subtype":"init","session_id":"sess_1"}`,
		`{"type":"result","subtype":"success","session_id":"sess_1","result":"完成"}`,
	)
	proc1.closeOutput()
	h.workers.spawnFunc = func(context.Context, host.SpawnSpec) (host.Process, error) { return proc1, nil }
	spec1 := defaultSpec(user, bot, "run_1", "att_1")
	spec1.Snapshot.ID = "snap_1"
	spec1.Snapshot.WorkspaceVersion = "ws_v1"
	run1, err := h.service.Start(ctx, spec1)
	if err != nil {
		t.Fatalf("Start run_1: %v", err)
	}
	collectEvents(run1)
	result1, err := run1.Wait()
	if err != nil {
		t.Fatalf("Wait run_1: %v", err)
	}
	if result1.Status != "ok" || result1.SessionID != "sess_1" {
		t.Fatalf("run_1 結果 = %+v", result1)
	}

	proc2 := newFakeProcess()
	proc2.send(`{"type":"system","subtype":"init","session_id":"sess_2"}`)
	h.creds.secret = &fakeSecret{value: []byte("test-token")}
	h.workers.spawnFunc = func(context.Context, host.SpawnSpec) (host.Process, error) { return proc2, nil }
	spec2 := defaultSpec(user, bot, "run_2", "att_2")
	spec2.Snapshot.ID = "snap_2"
	spec2.Snapshot.WorkspaceVersion = "ws_v2"
	run2, err := h.service.Start(ctx, spec2)
	if err != nil {
		t.Fatalf("Start run_2: %v", err)
	}
	waitEvent(t, run2.Events(), func(ev protocol.EngineEvent) bool {
		return ev.Type == "session" && ev.SessionID == "sess_2"
	})
	if err := run2.Interrupt(); err != nil {
		t.Fatalf("Interrupt run_2: %v", err)
	}
	for range run2.Events() {
	}
	if _, err := run2.Wait(); err != nil {
		t.Fatalf("Wait run_2: %v", err)
	}

	var candidate string
	if err := h.db.Read(ctx).QueryRowContext(ctx,
		`SELECT session_id FROM engine_sessions WHERE owner_user_id = ? AND bot_id = ? AND room_id = ?`,
		user.ID, bot.ID, spec2.RoomID,
	).Scan(&candidate); err != nil {
		t.Fatalf("查詢 engine_sessions: %v", err)
	}
	if candidate != "sess_2" {
		t.Fatalf("engine_sessions 候選 = %q，預期 sess_2", candidate)
	}

	if got, ok, err := h.service.Checkpoint(ctx, user.ID, "run_1", "snap_1", "ws_v1"); err != nil || !ok || got != "sess_1" {
		t.Fatalf("Checkpoint run_1 = (%q, %v, %v)，預期 sess_1", got, ok, err)
	}

	cases := []struct {
		name  string
		owner string
		run   string
		snap  string
		ws    string
	}{
		{"中斷的 run 不得借用房間候選", user.ID, "run_2", "snap_2", "ws_v2"},
		{"同一 run 不同 snapshot", user.ID, "run_1", "snap_2", "ws_v1"},
		{"同一 run 不同 workspace_version", user.ID, "run_1", "snap_1", "ws_v2"},
		{"不同 owner", "usr_bob", "run_1", "snap_1", "ws_v1"},
		{"借用另一 run 的 snapshot", user.ID, "run_2", "snap_1", "ws_v1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok, err := h.service.Checkpoint(ctx, tc.owner, tc.run, tc.snap, tc.ws)
			if err != nil || ok || got != "" {
				t.Fatalf("Checkpoint = (%q, %v, %v)，預期找不到", got, ok, err)
			}
		})
	}
}

func TestEnsureStoppedConfirmsWorkerAttempt(t *testing.T) {
	ctx := context.Background()
	user := defaultUser()

	t.Run("要求 worker 停止並確認 attempt 不在執行清單", func(t *testing.T) {
		h := newHarness(t)
		if err := h.service.EnsureStopped(ctx, user, "run_1", "att_1"); err != nil {
			t.Fatalf("EnsureStopped: %v", err)
		}
		_, _, _, statusCalls, stopCalls := h.workers.snapshot()
		if statusCalls < 1 || len(stopCalls) != 1 {
			t.Fatalf("Status 次數=%d StopAttempt 次數=%d，應先查狀態再停止", statusCalls, len(stopCalls))
		}
		if stopCalls[0].runID != "run_1" || stopCalls[0].attemptID != "att_1" ||
			stopCalls[0].identity.UID != user.UnixUID || stopCalls[0].identity.Name != user.UnixUser ||
			stopCalls[0].identity.Home != filepath.Join(testDataRoot, "homes", "alice") {
			t.Fatalf("StopAttempt 參數 = %+v", stopCalls[0])
		}
		statuses := h.workers.statuses()
		if len(statuses) < 2 || statuses[0].Home != filepath.Join(testDataRoot, "homes", "alice") {
			t.Fatalf("Status 身分 = %+v，應帶完整家目錄", statuses)
		}
	})

	t.Run("worker 回報仍未停止時不得假裝成功", func(t *testing.T) {
		h := newHarness(t)
		h.workers.activeAttempts = []string{"att_1"}
		err := h.service.EnsureStopped(ctx, user, "run_1", "att_1")
		assertProtocolError(t, err, "worker_unavailable")
	})

	t.Run("worker 無法連線時回 worker_unavailable", func(t *testing.T) {
		h := newHarness(t)
		h.workers.statusErr = errors.New("socket 不通")
		err := h.service.EnsureStopped(ctx, user, "run_1", "att_1")
		assertProtocolError(t, err, "worker_unavailable")
	})

	t.Run("身分查詢失敗時不呼叫 worker", func(t *testing.T) {
		h := newHarness(t)
		h.identities.err = errors.New("identity 暫時不可用")
		err := h.service.EnsureStopped(ctx, user, "run_1", "att_1")
		assertProtocolError(t, err, "invalid_request")
		_, _, _, statusCalls, stopCalls := h.workers.snapshot()
		if statusCalls != 0 || len(stopCalls) != 0 {
			t.Fatalf("身分查詢失敗時不應呼叫 worker: status=%d stop=%d", statusCalls, len(stopCalls))
		}
	})
}

func TestStalledProcessInterruptedAndReaped(t *testing.T) {
	ctx := context.Background()
	const stopGrace = 150 * time.Millisecond
	h := newHarnessWithOptions(t, engine.Options{
		StallAfter: 30 * time.Millisecond,
		StopGrace:  stopGrace,
	})
	h.creds.secret = &fakeSecret{value: []byte("token")}
	proc := newFakeProcess()
	h.workers.spawnFunc = func(context.Context, host.SpawnSpec) (host.Process, error) { return proc, nil }

	run, err := h.service.Start(ctx, defaultSpec(defaultUser(), defaultBot(), "run_stall", "att_stall"))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	events := collectEvents(run)
	stalled := false
	for _, event := range events {
		if event.Event.Type == "error" && event.Event.Code == "stalled" {
			stalled = true
		}
	}
	if !stalled {
		t.Fatalf("未收到 stalled 事件: %+v", events)
	}
	result, err := run.Wait()
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if result.Status != "failed" {
		t.Fatalf("result.Status = %q，預期 failed", result.Status)
	}
	cancelCalls, waitCalls, cancelDeadline := proc.stats()
	if cancelCalls != 1 || waitCalls < 1 {
		t.Fatalf("Cancel 次數=%d Wait 次數=%d，預期程序已中斷並回收", cancelCalls, waitCalls)
	}
	if cancelDeadline <= 0 || cancelDeadline > stopGrace+50*time.Millisecond {
		t.Fatalf("Cancel deadline = %v，應受 StopGrace %v 限制", cancelDeadline, stopGrace)
	}
}

func TestAuthExpiredMarksOwnCredential(t *testing.T) {
	ctx := context.Background()
	user := defaultUser()
	bot := defaultBot()
	h := newHarness(t)
	h.creds.secret = &fakeSecret{value: []byte("token")}
	proc := newFakeProcess()
	proc.send(`{"type":"result","subtype":"error","is_error":true,"session_id":"sess_auth","error":{"code":"oauth_expired","message":"登入過期"},"result":"登入過期"}`)
	proc.closeOutput()
	h.workers.spawnFunc = func(context.Context, host.SpawnSpec) (host.Process, error) { return proc, nil }

	spec := defaultSpec(user, bot, "run_auth", "att_auth")
	spec.Plan.CredentialID = "cred_alice_only"
	run, err := h.service.Start(ctx, spec)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	events := collectEvents(run)
	sawAuthExpired := false
	for _, event := range events {
		if event.Event.Type == "error" && event.Event.Code == "auth_expired" {
			sawAuthExpired = true
		}
	}
	if !sawAuthExpired {
		t.Fatalf("未收到 auth_expired 事件: %+v", events)
	}
	result, err := run.Wait()
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if result.Status != "failed" {
		t.Fatalf("result.Status = %q，預期 failed", result.Status)
	}
	calls := h.creds.expired()
	if len(calls) != 1 {
		t.Fatalf("MarkExpired 次數 = %d，預期 1", len(calls))
	}
	if calls[0].ownerID != user.ID || calls[0].credentialID != "cred_alice_only" {
		t.Fatalf("MarkExpired 參數 = %+v，應只標記本人憑證", calls[0])
	}
}

func TestRunLimitsFromPolicy(t *testing.T) {
	ctx := context.Background()
	user := defaultUser()
	bot := defaultBot()

	t.Run("工具呼叫超過政策上限回 done limit 並停止程序", func(t *testing.T) {
		h := newHarness(t)
		policy := defaultPolicy()
		policy.RunLimits = protocol.RunLimits{MaxMinutes: 30, MaxToolCalls: 2}
		h.policies.setPolicy(policy)
		h.creds.secret = &fakeSecret{value: []byte("token")}
		proc := newFakeProcess()
		proc.send(
			`{"type":"system","subtype":"init","session_id":"sess_limit"}`,
			`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"tool_1","name":"Read","input":{"file_path":"a.md"}}]}}`,
			`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"tool_2","name":"Read","input":{"file_path":"b.md"}}]}}`,
			`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"tool_3","name":"Read","input":{"file_path":"c.md"}}]}}`,
			`{"type":"result","subtype":"success","session_id":"sess_limit","result":"不應完成"}`,
		)
		proc.closeOutput()
		h.workers.spawnFunc = func(context.Context, host.SpawnSpec) (host.Process, error) { return proc, nil }

		run, err := h.service.Start(ctx, defaultSpec(user, bot, "run_limit", "att_limit"))
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		events := collectEvents(run)
		result, err := run.Wait()
		if err != nil {
			t.Fatalf("Wait: %v", err)
		}
		if result.Status != "limit" {
			t.Fatalf("result.Status = %q，預期 limit", result.Status)
		}
		toolCalls := 0
		limitDone := false
		for _, event := range events {
			if event.Event.Type == "tool.call" {
				toolCalls++
			}
			if event.Event.Type == "done" && event.Event.Status == "limit" {
				limitDone = true
			}
		}
		if toolCalls != 3 || !limitDone {
			t.Fatalf("toolCalls=%d limitDone=%v，事件=%+v", toolCalls, limitDone, events)
		}
		cancelCalls, waitCalls, _ := proc.stats()
		if cancelCalls < 1 || waitCalls < 1 {
			t.Fatalf("程序未停止: cancel=%d wait=%d", cancelCalls, waitCalls)
		}
		if sid, ok, err := h.service.Checkpoint(ctx, user.ID, "run_limit", "snap_run_limit", "ws_v1"); err != nil || ok || sid != "" {
			t.Fatalf("limit 不應寫入已確認 checkpoint: (%q, %v, %v)", sid, ok, err)
		}
	})

	t.Run("期限超過政策上限回 done limit", func(t *testing.T) {
		clock := newFakeClock(time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC))
		h := newHarnessWithOptions(t, engine.Options{Now: clock.Now})
		policy := defaultPolicy()
		policy.RunLimits = protocol.RunLimits{MaxMinutes: 1, MaxToolCalls: 100}
		h.policies.setPolicy(policy)
		h.creds.secret = &fakeSecret{value: []byte("token")}
		proc := newFakeProcess()
		proc.send(`{"type":"system","subtype":"init","session_id":"sess_min"}`)
		h.workers.spawnFunc = func(context.Context, host.SpawnSpec) (host.Process, error) { return proc, nil }

		run, err := h.service.Start(ctx, defaultSpec(user, bot, "run_min", "att_min"))
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		waitEvent(t, run.Events(), func(ev protocol.EngineEvent) bool { return ev.Type == "session" })
		clock.Advance(2 * time.Minute)
		proc.send(`{"type":"assistant","message":{"content":[{"type":"text","text":"太晚了"}]}}`)

		remaining := collectEvents(run)
		result, err := run.Wait()
		if err != nil {
			t.Fatalf("Wait: %v", err)
		}
		if result.Status != "limit" {
			t.Fatalf("result.Status = %q，預期 limit", result.Status)
		}
		limitDone := false
		for _, event := range remaining {
			if event.Event.Type == "done" && event.Event.Status == "limit" {
				limitDone = true
			}
		}
		if !limitDone {
			t.Fatalf("未收到 done limit: %+v", remaining)
		}
		if sid, ok, err := h.service.Checkpoint(ctx, user.ID, "run_min", "snap_run_min", "ws_v1"); err != nil || ok || sid != "" {
			t.Fatalf("limit 不應寫入已確認 checkpoint: (%q, %v, %v)", sid, ok, err)
		}
	})

	t.Run("政策允許時可完成回合", func(t *testing.T) {
		h := newHarness(t)
		policy := defaultPolicy()
		policy.RunLimits = protocol.RunLimits{MaxMinutes: 30, MaxToolCalls: 5}
		h.policies.setPolicy(policy)
		h.creds.secret = &fakeSecret{value: []byte("token")}
		proc := newFakeProcess()
		proc.send(
			`{"type":"system","subtype":"init","session_id":"sess_ok"}`,
			`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"tool_1","name":"Read","input":{"file_path":"a.md"}}]}}`,
			`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"tool_2","name":"Read","input":{"file_path":"b.md"}}]}}`,
			`{"type":"result","subtype":"success","session_id":"sess_ok","result":"完成"}`,
		)
		proc.closeOutput()
		h.workers.spawnFunc = func(context.Context, host.SpawnSpec) (host.Process, error) { return proc, nil }

		run, err := h.service.Start(ctx, defaultSpec(user, bot, "run_ok", "att_ok"))
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		collectEvents(run)
		result, err := run.Wait()
		if err != nil {
			t.Fatalf("Wait: %v", err)
		}
		if result.Status != "ok" || result.SessionID != "sess_ok" {
			t.Fatalf("結果 = %+v", result)
		}
		if sid, ok, err := h.service.Checkpoint(ctx, user.ID, "run_ok", "snap_run_ok", "ws_v1"); err != nil || !ok || sid != "sess_ok" {
			t.Fatalf("Checkpoint = (%q, %v, %v)", sid, ok, err)
		}
	})
}

func TestWorkerFinalizationFailureRejectsSuccessfulAnswer(t *testing.T) {
	h := newHarness(t)
	p := newFakeProcess()
	p.waitErr = errors.New("frozen workspace 驗證失敗")
	h.workers.spawnFunc = func(context.Context, host.SpawnSpec) (host.Process, error) { return p, nil }
	spec := defaultSpec(defaultUser(), defaultBot(), "run_integrity", "att_integrity")
	run, err := h.service.Start(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	p.send(`{"type":"system","subtype":"init","session_id":"sess_integrity"}`, `{"type":"result","subtype":"success","session_id":"sess_integrity","result":"不得提交的回答"}`)
	p.closeOutput()
	for range run.Events() {
	}
	result, err := run.Wait()
	if err == nil || result.Status != "failed" || result.FinalText != "" {
		t.Fatalf("收尾失敗不能成功：%+v %v", result, err)
	}
	_, ok, err := h.service.Checkpoint(context.Background(), spec.Owner.ID, spec.RunID, spec.Snapshot.ID, spec.Snapshot.WorkspaceVersion)
	if err != nil || ok {
		t.Fatalf("驗證失敗不得確認 checkpoint：%v %v", ok, err)
	}
}

type testWorkspaces struct{}

func (testWorkspaces) Workspace(_ context.Context, owner, version string) (protocol.Workspace, error) {
	return protocol.Workspace{OwnerUserID: owner, Version: version, ManifestSHA256: strings.Repeat("a", 64)}, nil
}

func TestStartPassesTrustedManifestHash(t *testing.T) {
	h := newHarness(t)
	spec := defaultSpec(defaultUser(), defaultBot(), "run_hash", "att_hash")
	_, _ = h.service.Start(context.Background(), spec)
	specs, _, _, _, _ := h.workers.snapshot()
	if len(specs) != 1 || specs[0].ManifestSHA256 != strings.Repeat("a", 64) {
		t.Fatal("必須將 files 可信 hash 傳給 worker")
	}
}
