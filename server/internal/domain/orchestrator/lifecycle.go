package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"

	"github.com/ihsieh31/alca-bots/server/internal/domain/contextpack"
	"github.com/ihsieh31/alca-bots/server/internal/domain/engine"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/bus"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

var (
	// ErrWorkerUnavailable 表示無法確認 worker 已收完程序，不能假設中斷成功。
	ErrWorkerUnavailable = &protocol.Error{Code: "worker_unavailable", MessageKey: "errors.worker_unavailable"}
	// ErrResumeConfirmation 表示找不到可驗證的 checkpoint，須取得本人同意才能開新 attempt。
	ErrResumeConfirmation = &protocol.Error{
		Code:       "resume_confirmation_required",
		MessageKey: "errors.resume_confirmation_required",
		Detail:     map[string]string{"reason": "checkpoint_unverified"},
	}
)

// Engine 是 Lifecycle 對 engine 的需求；由 engine.Service 實作。
type Engine interface {
	Plan(context.Context, protocol.Bot, protocol.User) (engine.EnginePlan, error)
	Start(context.Context, engine.RunSpec) (engine.Run, error)
	EnsureStopped(context.Context, protocol.User, string, string) error
	Checkpoint(context.Context, string, string, string, string) (string, bool, error)
}

// finalizationText 是 finalization JSON 的合同內容；文字與事件摘要都在 claim 前持久化。
type finalizationText struct {
	Text       string                  `json:"text"`
	EventCount int                     `json:"event_count"`
	Events     []protocol.AttemptEvent `json:"events"`
}

// Lifecycle 管理單一 run 從快照、attempt 到取消、最終回覆與用量的完整生命週期。
type Lifecycle struct {
	repo     *Repository
	users    Users
	bots     Bots
	messages Messages
	build    Builder
	engine   Engine
	policy   Policies
	events   *bus.Client

	locks  sync.Map
	closed atomic.Bool
}

type runLock struct {
	wg sync.Mutex
}

// NewLifecycle 建立 run 生命週期用例。
func NewLifecycle(repo *Repository, users Users, bots Bots, m Messages, build Builder, e Engine, g Policies, events *bus.Client) *Lifecycle {
	return &Lifecycle{
		repo: repo, users: users, bots: bots, messages: m,
		build: build, engine: e, policy: g, events: events,
	}
}

func (l *Lifecycle) lock(runID string) *runLock {
	if l.closed.Load() {
		return nil
	}
	lock, _ := l.locks.LoadOrStore(runID, &runLock{})
	return lock.(*runLock)
}

func (l *Lifecycle) ready() error {
	if l == nil || l.repo == nil || l.users == nil || l.bots == nil || l.messages == nil ||
		l.build == nil || l.engine == nil || l.policy == nil {
		return errors.New("orchestrator: 生命週期缺少必要依賴")
	}
	return nil
}

func principalFor(ownerID string) protocol.Principal {
	return protocol.Principal{UserID: ownerID, Role: "owner"}
}

// OwnsRun 再次授權 principal 是否擁有指定 run；別人的 run 回 not_found。
func (l *Lifecycle) OwnsRun(ctx context.Context, p protocol.Principal, runID string) error {
	if err := l.ready(); err != nil {
		return err
	}
	if p.UserID == "" || runID == "" {
		return ErrNotFound
	}
	_, err := l.repo.Get(ctx, p.UserID, runID)
	return err
}

// ListRuns 回傳 principal 在指定房間自己的 run。
func (l *Lifecycle) ListRuns(ctx context.Context, p protocol.Principal, roomID string) ([]protocol.Run, error) {
	if err := l.ready(); err != nil {
		return nil, err
	}
	if p.UserID == "" {
		return []protocol.Run{}, nil
	}
	return l.repo.ListRuns(ctx, p.UserID, roomID)
}

// GetRun 回傳 principal 擁有的單一 run 投影；別人的 run 回 not_found。
func (l *Lifecycle) GetRun(ctx context.Context, p protocol.Principal, runID string) (protocol.Run, error) {
	if err := l.ready(); err != nil {
		return protocol.Run{}, err
	}
	if p.UserID == "" || runID == "" {
		return protocol.Run{}, ErrNotFound
	}
	return l.repo.Get(ctx, p.UserID, runID)
}

// ActiveRuns 一次查詢回傳 principal 已授權房間的活動 run 摘要。
func (l *Lifecycle) ActiveRuns(ctx context.Context, p protocol.Principal, roomIDs []string) (map[string]protocol.RoomActiveRun, error) {
	if err := l.ready(); err != nil {
		return nil, err
	}
	if p.UserID == "" {
		return map[string]protocol.RoomActiveRun{}, nil
	}
	return l.repo.ActiveRuns(ctx, p.UserID, roomIDs)
}

// Cancel 在 same-run 鎖下與最終回覆競爭；queued 直接終態，已啟動的程序收完才標 cancelled。
func (l *Lifecycle) Cancel(ctx context.Context, p protocol.Principal, runID string) (protocol.Run, error) {
	if err := l.ready(); err != nil {
		return protocol.Run{}, err
	}
	if err := l.OwnsRun(ctx, p, runID); err != nil {
		return protocol.Run{}, err
	}
	lock := l.lock(runID)
	lock.wg.Lock()
	defer lock.wg.Unlock()

	run, err := l.repo.Get(ctx, p.UserID, runID)
	if err != nil {
		return protocol.Run{}, err
	}
	claimed, err := l.repo.ClaimCancel(ctx, p.UserID, runID)
	if err != nil {
		return protocol.Run{}, err
	}
	if !claimed && run.State != protocol.RunQueued {
		return l.repo.Get(ctx, p.UserID, runID)
	}
	if run.State == protocol.RunQueued {
		updated, err := l.repo.Get(ctx, p.UserID, runID)
		if err != nil {
			return protocol.Run{}, err
		}
		l.publishState(ctx, run, updated)
		return updated, nil
	}
	user, err := l.users.GetUser(ctx, p.UserID)
	if err != nil {
		return protocol.Run{}, err
	}
	if err := l.engine.EnsureStopped(ctx, user, runID, run.CurrentAttemptID); err != nil {
		return protocol.Run{}, fmt.Errorf("%w: %v", ErrWorkerUnavailable, err)
	}
	updated, err := l.repo.Get(ctx, p.UserID, runID)
	if err != nil {
		return protocol.Run{}, err
	}
	if run.State != protocol.RunCancelled && run.CurrentAttemptID != "" {
		if err := l.repo.Transition(ctx, p.UserID, runID, run.CurrentAttemptID, run.State, protocol.RunCancelled, ""); err != nil {
			var protocolErr *protocol.Error
			if !errors.As(err, &protocolErr) || protocolErr.Code != "conflict" {
				return protocol.Run{}, err
			}
		}
		updated, err = l.repo.Get(ctx, p.UserID, runID)
		if err != nil {
			return protocol.Run{}, err
		}
	}
	l.publishState(ctx, run, updated)
	return updated, nil
}

// Resume 驗證本人、中斷狀態、請求鍵與 checkpoint，並以原快照開新 attempt。
func (l *Lifecycle) Resume(ctx context.Context, p protocol.Principal, runID string, intent protocol.ResumeIntent) (protocol.Run, error) {
	if err := l.ready(); err != nil {
		return protocol.Run{}, err
	}
	if err := l.OwnsRun(ctx, p, runID); err != nil {
		return protocol.Run{}, err
	}
	lock := l.lock(runID)
	lock.wg.Lock()
	defer lock.wg.Unlock()

	run, err := l.repo.Get(ctx, p.UserID, runID)
	if err != nil {
		return protocol.Run{}, err
	}
	if intent.ClientID != "" {
		existing, expected, err := resumeAttemptByKey(ctx, l.repo, p.UserID, runID, intent.ClientID)
		if err != nil {
			return protocol.Run{}, err
		}
		if existing.ID != "" && expected == intent.ExpectedAttemptID {
			return l.repo.Get(ctx, p.UserID, runID)
		}
	}
	if run.State != protocol.RunInterrupted {
		return protocol.Run{}, fmt.Errorf("%w: 只有 interrupted 的 run 可以續跑", ErrConflict)
	}
	if intent.ClientID == "" || intent.ExpectedAttemptID != run.CurrentAttemptID {
		return protocol.Run{}, fmt.Errorf("%w: 續跑請求鍵與目前 attempt 不符", ErrConflict)
	}
	snapshot, err := l.repo.Snapshot(ctx, p.UserID, runID)
	if err != nil {
		return protocol.Run{}, err
	}
	bot, err := l.bots.Get(ctx, p.UserID, run.BotID)
	if err != nil {
		return protocol.Run{}, err
	}
	if !intent.AllowFreshAttempt {
		sessionID, ok, err := l.engine.Checkpoint(ctx, p.UserID, runID, snapshot.ID, snapshot.WorkspaceVersion)
		if err != nil {
			return protocol.Run{}, err
		}
		if !ok || sessionID == "" || bot.ID == "" {
			return protocol.Run{}, ErrResumeConfirmation
		}
	}
	if _, err := l.repo.BeginAttempt(ctx, p.UserID, runID, intent); err != nil {
		return protocol.Run{}, err
	}
	updated, err := l.repo.Get(ctx, p.UserID, runID)
	if err != nil {
		return protocol.Run{}, err
	}
	l.publishState(ctx, run, updated)
	return updated, nil
}

// Execute 執行一個已保留名額的 run：保存快照、啟動 attempt、採納事件並完成收尾。
func (l *Lifecycle) Execute(ctx context.Context, run protocol.Run) error {
	if err := l.ready(); err != nil {
		return err
	}
	lock := l.lock(run.ID)
	lock.wg.Lock()
	defer lock.wg.Unlock()

	current, err := l.repo.Get(ctx, run.OwnerUserID, run.ID)
	if err != nil {
		return err
	}
	if isActiveState(current.State) {
		return fmt.Errorf("%w: run 已在執行中", ErrConflict)
	}
	if current.State != protocol.RunQueued {
		return nil
	}

	snapshot, err := l.repo.Snapshot(ctx, current.OwnerUserID, current.ID)
	if err != nil {
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		built, err := l.build.Build(ctx, contextpack.BuildInput{
			OwnerUserID:      current.OwnerUserID,
			RunID:            current.ID,
			BotID:            current.BotID,
			RoomID:           current.RoomID,
			TriggerMessageID: current.TriggerMessageID,
			WorkspaceVersion: "",
			TriggerSeq:       current.TriggerSeq,
		})
		if err != nil {
			return l.fail(ctx, current, err)
		}
		built.OwnerUserID = current.OwnerUserID
		built.RunID = current.ID
		built.TriggerMessageID = current.TriggerMessageID
		built.ToSeq = current.TriggerSeq
		built.FromSeq = current.TriggerSeq
		snapshot, err = l.repo.SaveSnapshot(ctx, built)
		if err != nil {
			return l.fail(ctx, current, err)
		}
	}

	attempt, err := l.repo.BeginAttempt(ctx, current.OwnerUserID, current.ID, protocol.ResumeIntent{})
	if err != nil {
		return l.fail(ctx, current, err)
	}
	if err := l.repo.Transition(ctx, current.OwnerUserID, current.ID, attempt.ID, protocol.RunQueued, protocol.RunStarting, ""); err != nil {
		return l.fail(ctx, current, err)
	}
	user, err := l.users.GetUser(ctx, current.OwnerUserID)
	if err != nil {
		return l.fail(ctx, current, err)
	}
	bot, err := l.bots.Get(ctx, current.OwnerUserID, current.BotID)
	if err != nil {
		return l.fail(ctx, current, err)
	}
	plan, err := l.engine.Plan(ctx, bot, user)
	if err != nil {
		return l.fail(ctx, current, err)
	}
	started, err := l.repo.Get(ctx, current.OwnerUserID, current.ID)
	if err != nil {
		return err
	}
	if err := l.repo.Transition(ctx, current.OwnerUserID, current.ID, attempt.ID, protocol.RunStarting, protocol.RunRunning, ""); err != nil {
		return l.fail(ctx, started, err)
	}
	l.publishState(ctx, started, mustGet(l.repo, ctx, current.OwnerUserID, current.ID))

	engineRun, err := l.engine.Start(ctx, engine.RunSpec{
		Owner: user, Bot: bot, RoomID: current.RoomID, RunID: current.ID,
		AttemptID: attempt.ID, Snapshot: snapshot, Plan: plan,
	})
	if err != nil {
		return l.fail(ctx, started, err)
	}

	// Serialize worker startup and finalization with cancellation, but
	// leave the lock available while the engine is running so Cancel can
	// stop it without waiting for a result it is meant to interrupt.
	lock.wg.Unlock()
	finalText, result, err := l.runAttempt(ctx, current, attempt.ID, engineRun)
	lock.wg.Lock()
	if err != nil {
		return l.fail(ctx, started, err)
	}
	if result.Status == "cancelled" || result.Status == "interrupted" {
		return nil
	}

	before, err := l.repo.Get(ctx, current.OwnerUserID, current.ID)
	if err != nil {
		return err
	}
	if before.State == protocol.RunCancelled {
		return nil
	}
	text := result.FinalText
	if text == "" {
		text = finalText
	}
	if text != "" {
		payload, err := json.Marshal(finalizationText{Text: text, Events: []protocol.AttemptEvent{}})
		if err != nil {
			return l.fail(ctx, before, err)
		}
		f := Finalization{OwnerUserID: current.OwnerUserID, RunID: current.ID, RoomID: current.RoomID, BotID: current.BotID, Text: string(payload)}
		claimed, err := l.repo.ClaimFinal(ctx, attempt.ID, f)
		if err != nil {
			return l.fail(ctx, before, err)
		}
		if claimed {
			message, err := l.messages.PostFinal(ctx, current.OwnerUserID, current.RoomID, current.ID, current.BotID, text)
			if err != nil {
				return err
			}
			if err := l.repo.CompleteFinal(ctx, current.OwnerUserID, current.ID, message.ID); err != nil {
				return err
			}
		}
	}
	return l.finishUsage(ctx, current, attempt.ID, plan, result)
}

func mustGet(repo *Repository, ctx context.Context, ownerID, runID string) protocol.Run {
	run, err := repo.Get(ctx, ownerID, runID)
	if err != nil {
		return protocol.Run{OwnerUserID: ownerID, ID: runID}
	}
	return run
}

func (l *Lifecycle) consumeEvents(ctx context.Context, run protocol.Run, attemptID string, events <-chan protocol.AttemptEvent) (string, error) {
	var finalText string
	for event := range events {
		if event.RunID != run.ID || event.AttemptID != attemptID {
			continue
		}
		if err := l.publishAttemptEvent(ctx, run.OwnerUserID, event); err != nil {
			return "", err
		}
		if event.Event.Type == "text.done" && event.Event.Text != "" {
			finalText = event.Event.Text
		}
	}
	return finalText, nil
}

func (l *Lifecycle) runAttempt(ctx context.Context, run protocol.Run, attemptID string, engineRun engine.Run) (string, engine.Result, error) {
	events := engineRun.Events()
	var finalText string
	var result engine.Result
	var resultErr error
	waitDone := make(chan struct{})
	go func() {
		result, resultErr = engineRun.Wait()
		close(waitDone)
	}()
	for {
		select {
		case <-ctx.Done():
			if err := engineRun.Interrupt(); err != nil {
				return "", engine.Result{}, err
			}
			<-waitDone
			return "", engine.Result{}, ctx.Err()
		case event, ok := <-events:
			if !ok {
				<-waitDone
				return finalText, result, resultErr
			}
			if event.RunID != run.ID || event.AttemptID != attemptID {
				continue
			}
			if err := l.publishAttemptEvent(ctx, run.OwnerUserID, event); err != nil {
				slog.Warn("orchestrator: 採納 attempt 事件失敗", "module", "orchestrator",
					"user_id", run.OwnerUserID, "run_id", run.ID, "attempt_id", attemptID, "code", errorCode(err))
			}
			if event.Event.Type == "text.done" && event.Event.Text != "" {
				finalText = event.Event.Text
			}
		case <-waitDone:
			return finalText, result, resultErr
		}
	}
}

func (l *Lifecycle) finishUsage(ctx context.Context, run protocol.Run, attemptID string, plan engine.EnginePlan, result engine.Result) error {
	var seconds int64
	receipt := protocol.UsageRecord{
		ReceiptID:  "rcp_usage_" + attemptID,
		UserID:     run.OwnerUserID,
		BotID:      run.BotID,
		Source:     plan.Source,
		Model:      plan.Model,
		Purpose:    "run",
		Runs:       1,
		RunSeconds: seconds,
	}
	if err := l.repo.RecordAttemptResult(ctx, run.OwnerUserID, run.ID, attemptID, receipt); err != nil {
		return err
	}
	return l.policy.RecordUsage(ctx, receipt)
}

func (l *Lifecycle) fail(ctx context.Context, run protocol.Run, cause error) error {
	if run.CurrentAttemptID == "" {
		return cause
	}
	current, err := l.repo.Get(ctx, run.OwnerUserID, run.ID)
	if err != nil || winnerOf(ctx, l.repo, current.OwnerUserID, current.ID) != "" {
		return cause
	}
	if err := l.repo.Transition(ctx, current.OwnerUserID, current.ID, run.CurrentAttemptID, current.State, protocol.RunFailed, errorCode(cause)); err != nil {
		return cause
	}
	l.publishState(ctx, current, mustGet(l.repo, ctx, current.OwnerUserID, current.ID))
	return cause
}

func (l *Lifecycle) publishState(ctx context.Context, from, to protocol.Run) {
	if l.events == nil || from.State == to.State && from.ErrorCode == to.ErrorCode {
		return
	}
	payload, err := bus.MarshalPayload(bus.RunStateChangedEvent{
		RunID: to.ID, BotID: to.BotID, RoomID: to.RoomID,
		From: string(from.State), To: string(to.State), ErrorCode: to.ErrorCode,
	})
	if err != nil {
		return
	}
	event, err := bus.NewEvent(bus.RunStateChanged, []string{to.OwnerUserID}, payload)
	if err != nil {
		return
	}
	_ = l.events.Publish(ctx, event)
}

func (l *Lifecycle) publishAttemptEvent(ctx context.Context, ownerID string, event protocol.AttemptEvent) error {
	if l.events == nil {
		return nil
	}
	payload, err := bus.MarshalPayload(bus.RunEventEvent{RunID: event.RunID, EngineEvent: event})
	if err != nil {
		return fmt.Errorf("orchestrator: 序列化 run.event: %w", err)
	}
	RunEventEvent, err := bus.NewEvent(bus.RunEvent, []string{ownerID}, payload)
	if err != nil {
		return fmt.Errorf("orchestrator: 建立 run.event: %w", err)
	}
	if err := l.events.Publish(ctx, RunEventEvent); err != nil {
		return fmt.Errorf("orchestrator: 發出 run.event: %w", err)
	}
	return nil
}
