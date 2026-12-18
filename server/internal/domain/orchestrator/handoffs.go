package orchestrator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

// HandoffLimits are supplied by the effective governance policy. ChainRuns
// includes the root run, while PerRun and PairTurns count child admissions.
type HandoffLimits struct {
	PerRun, MaxHops, ChainRuns, PairTurns int
}

// HandoffCause is assembled by a trusted M2 scheduler from a committed group
// message and the room-scoped recipient IDs selected by Messaging.
type HandoffCause struct {
	OwnerUserID, RoomID, SourceRunID, MessageID string
	Seq                                         int64
	BotIDs                                      []string
}

type HandoffDecision struct {
	Runs       []protocol.Run
	HaltReason string
}

// QueueHandoffs atomically authorizes and queues bot-originated runs. A
// persisted refusal is returned as state, not as a retryable request failure.
// The caller consumes its room cursor only after this durable decision;
// retries check the source run receipt before adding any queue entries.
func (c *Collaboration) QueueHandoffs(ctx context.Context, cause HandoffCause, limits HandoffLimits) (HandoffDecision, error) {
	if cause.OwnerUserID == "" || cause.RoomID == "" || cause.SourceRunID == "" || cause.MessageID == "" || cause.Seq <= 0 ||
		limits.PerRun < 0 || limits.MaxHops < 0 || limits.ChainRuns < 1 || limits.PairTurns < 0 {
		return HandoffDecision{}, ErrInvalidRequest
	}
	targets := make([]string, 0, len(cause.BotIDs))
	seen := make(map[string]bool, len(cause.BotIDs))
	for _, id := range cause.BotIDs {
		if id == "" || strings.TrimSpace(id) != id {
			return HandoffDecision{}, ErrInvalidRequest
		}
		if !seen[id] {
			targets = append(targets, id)
			seen[id] = true
		}
	}
	encoded, err := json.Marshal(targets)
	if err != nil {
		return HandoffDecision{}, err
	}
	var result HandoffDecision
	err = c.repo.db.Write(ctx, func(tx *sql.Tx) error {
		owner, source := cause.OwnerUserID, cause.SourceRunID
		var room, bot, final string
		var state protocol.RunState
		err := tx.QueryRowContext(ctx, `SELECT room_id,bot_id,state,COALESCE(final_message_id,'') FROM orchestrator_runs WHERE owner_user_id=? AND id=?`, owner, source).
			Scan(&room, &bot, &state, &final)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if room != cause.RoomID {
			return ErrNotFound
		}
		if state != protocol.RunCompleted || final != cause.MessageID {
			return ErrConflict
		}
		if seen[bot] {
			return ErrInvalidRequest
		}
		var oldMessage string
		var oldSeq int64
		err = tx.QueryRowContext(ctx, `SELECT source_message_id,source_seq,halt_reason FROM orchestrator_handoffs
			WHERE owner_user_id=? AND source_run_id=?`, owner, source).Scan(&oldMessage, &oldSeq, &result.HaltReason)
		if err == nil {
			if oldMessage != cause.MessageID || oldSeq != cause.Seq {
				return ErrConflict
			}
			result.Runs, err = readHandoffRuns(ctx, tx, owner, source)
			return err
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		root, hop := source, 0
		err = tx.QueryRowContext(ctx, `SELECT root_run_id,hop FROM orchestrator_handoff_runs WHERE owner_user_id=? AND child_run_id=?`, owner, source).
			Scan(&root, &hop)
		if errors.Is(err, sql.ErrNoRows) {
			root, hop = source, 0
		} else if err != nil {
			return err
		}
		if len(targets) > 0 {
			result.HaltReason, err = checkHandoffLimits(ctx, tx, owner, root, bot, hop, targets, limits)
			if err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO orchestrator_handoffs(owner_user_id,source_run_id,source_message_id,source_seq,targets_json,halt_reason)
			VALUES(?,?,?,?,?,?)`, owner, source, cause.MessageID, cause.Seq, string(encoded), result.HaltReason)
		if err != nil || result.HaltReason != "" {
			return err
		}
		for i, target := range targets {
			id, err := protocol.NewID("run")
			if err != nil {
				return err
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO orchestrator_runs(id,owner_user_id,bot_id,room_id,chain_id,trigger_kind,trigger_ref,trigger_seq,mode,state,queued_at)
				VALUES(?,?,?,?,?,'message',?,?,?,?,?)`, id, owner, target, room, root, cause.MessageID, cause.Seq, modeNormal, protocol.RunQueued, nowText())
			if err != nil {
				return err
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO orchestrator_handoff_runs(owner_user_id,source_run_id,child_run_id,root_run_id,position,hop)
				VALUES(?,?,?,?,?,?)`, owner, source, id, root, i, hop+1)
			if err != nil {
				return err
			}
		}
		result.Runs, err = readHandoffRuns(ctx, tx, owner, source)
		return err
	})
	return result, err
}

func checkHandoffLimits(ctx context.Context, tx *sql.Tx, owner, root, from string, hop int, targets []string, limits HandoffLimits) (string, error) {
	if len(targets) > limits.PerRun {
		return "run_handoff_limit", nil
	}
	if hop >= limits.MaxHops {
		return "chain_hop_limit", nil
	}
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM orchestrator_handoff_runs WHERE owner_user_id=? AND root_run_id=?`, owner, root).
		Scan(&count); err != nil {
		return "", err
	}
	if count >= limits.ChainRuns || len(targets) > limits.ChainRuns-count-1 {
		return "chain_run_limit", nil
	}
	for _, to := range targets {
		var turns int
		err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM orchestrator_handoff_runs h
			JOIN orchestrator_runs a ON a.owner_user_id=h.owner_user_id AND a.id=h.source_run_id
			JOIN orchestrator_runs b ON b.owner_user_id=h.owner_user_id AND b.id=h.child_run_id
			WHERE h.owner_user_id=? AND h.root_run_id=? AND ((a.bot_id=? AND b.bot_id=?) OR (a.bot_id=? AND b.bot_id=?))`,
			owner, root, from, to, to, from).Scan(&turns)
		if err != nil {
			return "", err
		}
		if turns >= limits.PairTurns {
			return "chain_pair_limit", nil
		}
	}
	return "", nil
}

func readHandoffRuns(ctx context.Context, q taskRows, owner, source string) ([]protocol.Run, error) {
	// The subquery provides ordered keys; scanRun continues to use its single
	// projection for all run readers instead of duplicating state mapping.
	rows, err := q.QueryContext(ctx, `SELECT child_run_id FROM orchestrator_handoff_runs WHERE owner_user_id=? AND source_run_id=? ORDER BY position`, owner, source)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return nil, err
	}
	out := make([]protocol.Run, 0, len(ids))
	for _, id := range ids {
		run, err := scanRun(q.QueryRowContext(ctx, `SELECT `+runSelectColumns+` FROM orchestrator_runs WHERE owner_user_id=? AND id=?`, owner, id))
		if err != nil {
			return nil, err
		}
		out = append(out, run)
	}
	return out, nil
}
