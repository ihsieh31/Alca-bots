package orchestrator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/bus"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

const disablePollInterval = 5 * time.Second

// Recover 處理所有 crash 窗口：先補最終回覆，再確認舊程序已收完，最後補取消與用量。
func (l *Lifecycle) Recover(ctx context.Context) error {
	if err := l.ready(); err != nil {
		return err
	}
	runs, err := l.repo.Unfinished(ctx)
	if err != nil {
		return err
	}
	for _, run := range runs {
		if err := l.recoverRun(ctx, run); err != nil {
			return err
		}
	}
	if err := l.recoverDisables(ctx); err != nil {
		return err
	}
	return l.subscribeRecoveryEvents(ctx)
}

func (l *Lifecycle) recoverRun(ctx context.Context, run protocol.Run) error {
	if run.FinalMessageID == "" {
		message, err := l.messages.FinalByRun(ctx, run.OwnerUserID, run.RoomID, run.ID)
		if err == nil && message.ID != "" {
			if err := l.repo.CompleteFinal(ctx, run.OwnerUserID, run.ID, message.ID); err != nil {
				return err
			}
			l.publishState(ctx, run, mustGet(l.repo, ctx, run.OwnerUserID, run.ID))
			return nil
		}
		if err != nil {
			// The Messages port belongs to another module and can return its
			// own typed not_found error, not this repository's sentinel.
			var boundaryErr *protocol.Error
			if !errors.As(err, &boundaryErr) || boundaryErr.Code != ErrNotFound.Code {
				return err
			}
		}
	}

	f, pending, err := l.repo.PendingFinal(ctx, run.OwnerUserID, run.ID)
	if err != nil {
		return err
	}
	if pending {
		if run.CurrentAttemptID != "" {
			user, err := l.users.GetUser(ctx, run.OwnerUserID)
			if err != nil {
				return err
			}
			if err := l.engine.EnsureStopped(ctx, user, run.ID, run.CurrentAttemptID); err != nil {
				return fmt.Errorf("%w: %v", ErrWorkerUnavailable, err)
			}
		}
		var text finalizationText
		if err := json.Unmarshal([]byte(f.Text), &text); err != nil {
			text.Text = f.Text
		}
		message, err := l.messages.PostFinal(ctx, f.OwnerUserID, f.RoomID, f.RunID, f.BotID, text.Text)
		if err != nil {
			return err
		}
		if err := l.repo.CompleteFinal(ctx, f.OwnerUserID, f.RunID, message.ID); err != nil {
			return err
		}
		l.publishState(ctx, run, mustGet(l.repo, ctx, run.OwnerUserID, run.ID))
		return l.recoverUsage(ctx, run)
	}

	if run.State == protocol.RunQueued {
		return nil
	}
	if run.CurrentAttemptID == "" {
		return nil
	}
	user, err := l.users.GetUser(ctx, run.OwnerUserID)
	if err != nil {
		return err
	}
	if err := l.engine.EnsureStopped(ctx, user, run.ID, run.CurrentAttemptID); err != nil {
		return fmt.Errorf("%w: %v", ErrWorkerUnavailable, err)
	}
	before, err := l.repo.Get(ctx, run.OwnerUserID, run.ID)
	if err != nil {
		return err
	}
	to := protocol.RunInterrupted
	code := ""
	if before.State == protocol.RunCancelled {
		to = protocol.RunCancelled
	} else if winnerOf(ctx, l.repo, run.OwnerUserID, run.ID) == winnerCancel {
		to = protocol.RunCancelled
	} else {
		code = "interrupted"
	}
	if err := l.repo.Transition(ctx, run.OwnerUserID, run.ID, run.CurrentAttemptID, before.State, to, code); err != nil {
		return err
	}
	l.publishState(ctx, before, mustGet(l.repo, ctx, run.OwnerUserID, run.ID))
	return l.recoverUsage(ctx, run)
}

func winnerOf(ctx context.Context, repo *Repository, ownerID, runID string) string {
	run, err := repo.Get(ctx, ownerID, runID)
	if err != nil {
		return ""
	}
	if run.State == protocol.RunCancelled {
		return winnerCancel
	}
	return ""
}

func resumeAttemptByKey(ctx context.Context, repo *Repository, ownerID, runID, key string) (Attempt, string, error) {
	var attempt Attempt
	var expected string
	err := repo.db.Read(ctx).QueryRowContext(ctx,
		`SELECT id, owner_user_id, run_id, n, worker_member_id, state, COALESCE(resume_key, ''), COALESCE(expected_attempt_id, '')
		 FROM orchestrator_run_attempts WHERE owner_user_id = ? AND run_id = ? AND resume_key = ?`,
		ownerID, runID, key,
	).Scan(&attempt.ID, &attempt.OwnerUserID, &attempt.RunID, &attempt.N, &attempt.WorkerMemberID, &attempt.State, &attempt.ResumeKey, &expected)
	if errors.Is(err, sql.ErrNoRows) {
		return Attempt{}, "", nil
	}
	if err != nil {
		return Attempt{}, "", fmt.Errorf("orchestrator: 查詢續跑請求鍵: %w", err)
	}
	return attempt, expected, nil
}

func (l *Lifecycle) recoverUsage(ctx context.Context, run protocol.Run) error {
	records, err := l.repo.UsageRecords(ctx, run.OwnerUserID, run.ID)
	if err != nil {
		return err
	}
	for _, record := range records {
		if record.ReceiptID == "" {
			continue
		}
		if err := l.policy.RecordUsage(ctx, record); err != nil {
			return err
		}
	}
	return nil
}

func (l *Lifecycle) recoverDisables(ctx context.Context) error {
	users, err := l.users.PendingDisables(ctx)
	if err != nil {
		return err
	}
	for _, user := range users {
		if err := l.disableUser(ctx, user); err != nil {
			return err
		}
	}
	return nil
}

func (l *Lifecycle) disableUser(ctx context.Context, user protocol.User) error {
	runs, err := l.repo.Unfinished(ctx)
	if err != nil {
		return err
	}
	for _, run := range runs {
		if run.OwnerUserID != user.ID {
			continue
		}
		if _, err := l.Cancel(ctx, principalFor(user.ID), run.ID); err != nil {
			return err
		}
	}
	return l.users.FinishDisable(ctx, user.ID)
}

func (l *Lifecycle) subscribeRecoveryEvents(ctx context.Context) error {
	if l.events == nil {
		return nil
	}
	_, err := l.events.Subscribe(
		[]bus.EventType{bus.UserDisabled},
		func(ctx context.Context, event bus.Event) {
			var payload bus.UserDisabledEvent
			if err := json.Unmarshal(event.Payload, &payload); err != nil || payload.UserID == "" {
				return
			}
			user, err := l.users.GetUser(ctx, payload.UserID)
			if err != nil || user.State != "disabled" {
				return
			}
			if err := l.disableUser(ctx, user); err != nil {
				slog.Warn("orchestrator: 停用收尾失敗",
					"module", "orchestrator", "user_id", payload.UserID, "code", errorCode(err))
			}
		},
		bus.SubOptions{Capacity: 16},
	)
	if err != nil {
		return fmt.Errorf("orchestrator: 訂閱 user.disabled: %w", err)
	}
	return nil
}

// Close 停止背景補查並等待執行中的 attempt；目前工作由 Scheduler 統一停止，這裡只釋放鎖表。
func (l *Lifecycle) Close(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	l.closed.Store(true)
	l.locks.Clear()
	return nil
}
