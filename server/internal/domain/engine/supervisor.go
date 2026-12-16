package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/domain/engine/adapters/claude"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/host"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

type run struct {
	svc     *Service
	spec    RunSpec
	plan    EnginePlan
	limits  protocol.RunLimits
	proc    host.Process
	parser  *claude.Parser
	baseCtx context.Context
	events  chan protocol.AttemptEvent

	stopCh   chan struct{}
	stopOnce sync.Once
	finishCh chan struct{}

	result  Result
	waitErr error

	// 以下欄位只由 supervise goroutine 存取。
	seq        int64
	sessionID  string
	lastText   string
	finalText  string
	toolCalls  int
	doneSeen   bool
	doneStatus string
	sawError   bool
	authMarked bool
	stopped    bool
	stopErr    error
	runErr     error
}

func newRun(svc *Service, spec RunSpec, plan EnginePlan, limits protocol.RunLimits, proc host.Process, baseCtx context.Context) *run {
	return &run{
		svc:      svc,
		spec:     spec,
		plan:     plan,
		limits:   limits,
		proc:     proc,
		parser:   claude.NewParser(),
		baseCtx:  baseCtx,
		events:   make(chan protocol.AttemptEvent, 128),
		stopCh:   make(chan struct{}),
		finishCh: make(chan struct{}),
	}
}

func (r *run) Events() <-chan protocol.AttemptEvent {
	return r.events
}

func (r *run) Interrupt() error {
	select {
	case <-r.finishCh:
		return nil
	default:
	}
	r.stopOnce.Do(func() { close(r.stopCh) })
	<-r.finishCh
	return r.stopErr
}

func (r *run) Wait() (Result, error) {
	<-r.finishCh
	return r.result, r.waitErr
}

func (r *run) supervise() {
	var result Result
	var waitErr error
	defer func() {
		close(r.events)
		r.result = result
		r.waitErr = waitErr
		close(r.finishCh)
	}()

	now := r.svc.now
	stallAfter := r.svc.stallAfter
	startedAt := now()
	var deadline time.Time
	if r.limits.MaxMinutes > 0 {
		deadline = startedAt.Add(time.Duration(r.limits.MaxMinutes) * time.Minute)
	}

	stallTimer := time.NewTimer(stallAfter)
	defer stallTimer.Stop()
	resetStall := func() {
		if !stallTimer.Stop() {
			select {
			case <-stallTimer.C:
			default:
			}
		}
		stallTimer.Reset(stallAfter)
	}

	var limitTimer *time.Timer
	var limitC <-chan time.Time
	if !deadline.IsZero() {
		wait := deadline.Sub(now())
		if wait < 0 {
			wait = 0
		}
		limitTimer = time.NewTimer(wait)
		defer limitTimer.Stop()
		limitC = limitTimer.C
	}

	out := r.proc.Output()
	for {
		select {
		case line, ok := <-out:
			if !ok {
				r.handleOutputClosed()
				result, waitErr = r.finishOutcome()
				return
			}
			if !deadline.IsZero() && !now().Before(deadline) {
				r.limitReached()
				result, waitErr = r.finishOutcome()
				return
			}
			resetStall()
			if r.handleLine(line, now, deadline) {
				result, waitErr = r.finishOutcome()
				return
			}
		case <-stallTimer.C:
			r.handleStall()
			result, waitErr = r.finishOutcome()
			return
		case <-limitC:
			r.limitReached()
			result, waitErr = r.finishOutcome()
			return
		case <-r.stopCh:
			r.handleInterrupt()
			result, waitErr = r.finishOutcome()
			return
		}
	}
}

func (r *run) handleLine(line json.RawMessage, now func() time.Time, deadline time.Time) bool {
	events, err := r.parser.Feed(line)
	if err != nil {
		slog.Warn("engine: 解析引擎輸出失敗",
			"module", "engine",
			"user_id", r.spec.Owner.ID,
			"run_id", r.spec.RunID,
			"attempt_id", r.spec.AttemptID,
			"code", "parse_failed",
		)
		return false
	}
	for _, event := range events {
		if !deadline.IsZero() && !now().Before(deadline) {
			r.limitReached()
			return true
		}
		if r.handleEvent(event) {
			return true
		}
	}
	return r.doneSeen
}

func (r *run) handleEvent(event protocol.EngineEvent) bool {
	switch event.Type {
	case "session":
		if event.SessionID != "" {
			r.sessionID = event.SessionID
			r.persistSessionCandidate(event.SessionID)
		}
	case "text.done":
		if event.Text != "" {
			r.lastText = event.Text
		}
	case "tool.call":
		r.toolCalls++
		r.emitEvent(event)
		if r.limits.MaxToolCalls > 0 && r.toolCalls > r.limits.MaxToolCalls {
			r.limitReached()
			return true
		}
		return false
	case "error":
		r.sawError = true
		if event.Code == "auth_expired" {
			r.markAuthExpired()
		}
	case "done":
		r.doneSeen = true
		r.doneStatus = event.Status
		if r.doneStatus == "" {
			r.doneStatus = "ok"
		}
		r.finalText = event.FinalText
		if r.finalText == "" {
			r.finalText = r.lastText
		} else {
			r.lastText = r.finalText
		}
	}
	r.emitEvent(event)
	return false
}

func (r *run) emitEvent(event protocol.EngineEvent) {
	r.seq++
	r.events <- protocol.AttemptEvent{
		RunID:     r.spec.RunID,
		AttemptID: r.spec.AttemptID,
		Seq:       r.seq,
		Event:     event,
	}
}

func (r *run) persistSessionCandidate(sessionID string) {
	ctx, cancel := context.WithTimeout(r.baseCtx, dbTimeout)
	defer cancel()
	now := r.svc.now
	updatedAt := now().UTC().Format(time.RFC3339)
	err := r.svc.db.Write(ctx, func(tx *sql.Tx) error {
		if err := r.upsertSessionTx(ctx, tx, sessionID, updatedAt); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `
			INSERT INTO engine_checkpoints(owner_user_id, run_id, attempt_id, snapshot_id, workspace_version, session_id, confirmed)
			VALUES(?, ?, ?, ?, ?, ?, 0)
			ON CONFLICT(owner_user_id, run_id, attempt_id) DO UPDATE SET
				snapshot_id = excluded.snapshot_id,
				workspace_version = excluded.workspace_version,
				session_id = excluded.session_id
			WHERE engine_checkpoints.confirmed = 0`,
			r.spec.Owner.ID, r.spec.RunID, r.spec.AttemptID,
			r.spec.Snapshot.ID, r.spec.Snapshot.WorkspaceVersion, sessionID,
		)
		return err
	})
	if err != nil {
		slog.Warn("engine: 寫入 session 候選失敗",
			"module", "engine",
			"user_id", r.spec.Owner.ID,
			"run_id", r.spec.RunID,
			"attempt_id", r.spec.AttemptID,
			"code", "session_persist_failed",
		)
	}
}

func (r *run) persistConfirmedCheckpoint() {
	ctx, cancel := context.WithTimeout(r.baseCtx, dbTimeout)
	defer cancel()
	now := r.svc.now
	updatedAt := now().UTC().Format(time.RFC3339)
	err := r.svc.db.Write(ctx, func(tx *sql.Tx) error {
		if err := r.upsertSessionTx(ctx, tx, r.sessionID, updatedAt); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `
			INSERT INTO engine_checkpoints(owner_user_id, run_id, attempt_id, snapshot_id, workspace_version, session_id, confirmed)
			VALUES(?, ?, ?, ?, ?, ?, 1)
			ON CONFLICT(owner_user_id, run_id, attempt_id) DO UPDATE SET
				snapshot_id = excluded.snapshot_id,
				workspace_version = excluded.workspace_version,
				session_id = excluded.session_id,
				confirmed = 1`,
			r.spec.Owner.ID, r.spec.RunID, r.spec.AttemptID,
			r.spec.Snapshot.ID, r.spec.Snapshot.WorkspaceVersion, r.sessionID,
		)
		return err
	})
	if err != nil {
		slog.Warn("engine: 寫入已確認 checkpoint 失敗",
			"module", "engine",
			"user_id", r.spec.Owner.ID,
			"run_id", r.spec.RunID,
			"attempt_id", r.spec.AttemptID,
			"code", "checkpoint_persist_failed",
		)
		r.runErr = fmt.Errorf("engine: 寫入已確認 checkpoint: %w", err)
	}
}

func (r *run) upsertSessionTx(ctx context.Context, tx *sql.Tx, sessionID, updatedAt string) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO engine_sessions(owner_user_id, bot_id, room_id, engine, credential_source, session_id, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(owner_user_id, bot_id, room_id) DO UPDATE SET
			engine = excluded.engine,
			credential_source = excluded.credential_source,
			session_id = excluded.session_id,
			updated_at = excluded.updated_at`,
		r.spec.Owner.ID, r.spec.Bot.ID, r.spec.RoomID,
		r.plan.Engine, r.plan.Source, sessionID, updatedAt,
	)
	return err
}

func (r *run) markAuthExpired() {
	if r.authMarked {
		return
	}
	r.authMarked = true
	ctx, cancel := context.WithTimeout(r.baseCtx, dbTimeout)
	defer cancel()
	if err := r.svc.creds.MarkExpired(ctx, r.spec.Owner.ID, r.plan.CredentialID); err != nil {
		slog.Warn("engine: 標記憑證過期失敗",
			"module", "engine",
			"user_id", r.spec.Owner.ID,
			"run_id", r.spec.RunID,
			"attempt_id", r.spec.AttemptID,
			"code", "mark_expired_failed",
		)
	}
}

func (r *run) limitReached() {
	if !r.doneSeen {
		r.doneSeen = true
		r.doneStatus = "limit"
		r.finalText = r.lastText
		r.emitEvent(protocol.EngineEvent{Type: "done", Status: "limit", FinalText: r.finalText})
	}
	r.stopProcess()
}

func (r *run) handleStall() {
	r.sawError = true
	r.emitEvent(protocol.EngineEvent{Type: "error", Code: "stalled", Message: "引擎長時間沒有回應"})
	r.stopProcess()
}

func (r *run) handleInterrupt() {
	r.stopProcess()
	if !r.doneSeen {
		r.doneSeen = true
		r.doneStatus = "interrupted"
		r.finalText = r.lastText
		r.emitEvent(protocol.EngineEvent{Type: "done", Status: "interrupted", FinalText: r.finalText})
	}
}

func (r *run) handleOutputClosed() {
	if !r.stopped {
		r.stopped = true
		ctx, cancel := context.WithTimeout(context.Background(), r.grace())
		err := r.proc.Wait(ctx)
		cancel()
		if err != nil {
			r.runErr = errors.Join(r.runErr, err)
		}
		if errors.Is(err, context.DeadlineExceeded) {
			r.stopped = false
			r.stopProcess()
		}
	}
	if !r.doneSeen && !r.sawError {
		r.sawError = true
		r.emitEvent(protocol.EngineEvent{Type: "error", Code: "process_crashed", Message: "引擎程序未正常結束"})
	}
}

func (r *run) reapAfterDone() {
	if r.stopped {
		return
	}
	r.stopped = true
	ctx, cancel := context.WithTimeout(context.Background(), r.grace())
	err := r.proc.Wait(ctx)
	cancel()
	if err != nil {
		r.runErr = errors.Join(r.runErr, err)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		r.stopped = false
		r.stopProcess()
	}
}

func (r *run) stopProcess() {
	if r.stopped {
		return
	}
	r.stopped = true
	grace := r.grace()
	deadline := time.Now().Add(grace)
	cancelCtx, cancel := context.WithDeadline(context.Background(), deadline)
	cancelErr := r.proc.Cancel(cancelCtx)
	cancel()
	remaining := time.Until(deadline)
	if remaining <= 0 {
		remaining = 50 * time.Millisecond
	}
	waitCtx, waitCancel := context.WithTimeout(context.Background(), remaining)
	waitErr := r.proc.Wait(waitCtx)
	waitCancel()
	if waitErr != nil {
		r.stopErr = fmt.Errorf("engine: 無法確認引擎程序已停止: %w", errors.Join(cancelErr, waitErr))
		slog.Warn("engine: 停止引擎程序未確認",
			"module", "engine",
			"user_id", r.spec.Owner.ID,
			"run_id", r.spec.RunID,
			"attempt_id", r.spec.AttemptID,
			"code", "stop_unconfirmed",
		)
	}
}

func (r *run) grace() time.Duration {
	if r.svc.stopGrace > 0 {
		return r.svc.stopGrace
	}
	return defaultStopGrace
}

func (r *run) finishOutcome() (Result, error) {
	if r.doneSeen {
		r.reapAfterDone()
	}
	if r.runErr == nil && r.stopErr == nil && r.doneSeen && r.doneStatus == "ok" && r.sessionID != "" {
		r.persistConfirmedCheckpoint()
	}
	status := r.doneStatus
	if status == "" {
		status = "failed"
	}
	result := Result{
		Status:    status,
		FinalText: r.finalText,
		SessionID: r.sessionID,
	}
	if result.FinalText == "" {
		result.FinalText = r.lastText
	}
	if err := errors.Join(r.runErr, r.stopErr); err != nil {
		result.Status = "failed"
		result.FinalText = ""
		return result, err
	}
	return result, nil
}
