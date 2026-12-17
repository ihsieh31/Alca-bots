package policy

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

// ReceiptAt is a committed transition and its position in the policy outbox.
type ReceiptAt struct {
	Seq     int64
	Receipt protocol.Receipt
}

// Receipts is an internal, coordinator-only read for the audit projector.
// The projector advances its own cursor only after idempotent audit append.
func (s *Approvals) Receipts(ctx context.Context, after int64, limit int) ([]ReceiptAt, error) {
	if after < 0 || limit < 1 || limit > 500 {
		return nil, ErrInvalid
	}
	rows, err := s.db.Read(ctx).QueryContext(ctx, `SELECT seq,receipt_id,approval_id,
		occurred_at_ms,actor_kind,user_id,action,state FROM policy_approval_receipts
		WHERE seq > ? ORDER BY seq LIMIT ?`, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]ReceiptAt, 0, limit)
	for rows.Next() {
		var item ReceiptAt
		var when int64
		var state State
		r := &item.Receipt
		if err := rows.Scan(&item.Seq, &r.ID, &r.TargetRef, &when, &r.ActorKind,
			&r.TargetUserID, &r.Action, &state); err != nil {
			return nil, err
		}
		r.TS = time.UnixMilli(when).UTC()
		if r.ActorKind == "user" {
			r.ActorUserID = r.TargetUserID
		}
		// No summary, executable parameters, fingerprint, claim key or session ID.
		r.DetailJSON, _ = json.Marshal(struct {
			State State `json:"state"`
		}{State: state})
		result = append(result, item)
	}
	return result, rows.Err()
}

func receipt(ctx context.Context, tx *sql.Tx, r Approval, now time.Time) error {
	action := "approval." + string(r.State)
	actor := "system"
	switch r.State {
	case Pending:
		action = "approval.requested"
	case Approved, Denied:
		actor = "user"
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO policy_approval_receipts
		(receipt_id,approval_id,occurred_at_ms,actor_kind,user_id,action,state)
		VALUES(?,?,?,?,?,?,?)`, r.ID+":"+string(r.State), r.ID, now.UnixMilli(),
		actor, r.UserID, action, r.State)
	return err
}
