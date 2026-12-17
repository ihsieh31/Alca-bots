package governance

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"time"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

const BudgetAdminCapability = "admin.manage"

type BudgetReconciliation struct {
	Actual   BudgetAmount `json:"actual_micros"`
	Evidence string       `json:"evidence"`
}

type reconciliationDetails struct {
	Month string `json:"month"`
	BudgetReconciliation
}

func requireBudgetAdmin(by protocol.Principal) error {
	if (by.Role != "owner" && by.Role != "admin") || by.UserID == "" || !by.Can(BudgetAdminCapability) {
		return &protocol.Error{Code: "forbidden", MessageKey: "errors.forbidden"}
	}
	return nil
}

func (l *BudgetLedger) AdminBalance(ctx context.Context, by protocol.Principal, bucket BudgetBucket) (BudgetBalance, error) {
	if err := requireBudgetAdmin(by); err != nil {
		return BudgetBalance{}, err
	}
	return l.Balance(ctx, bucket)
}

// Reconcile closes a pending hold using verified statement evidence. The
// same transaction records an actor-attributed governance receipt. It
// cannot overrule a provider settlement or grant another upstream send.
func (l *BudgetLedger) Reconcile(ctx context.Context, by protocol.Principal, bucket BudgetBucket, id string, decision BudgetReconciliation) (protocol.Receipt, error) {
	if err := requireBudgetAdmin(by); err != nil {
		return protocol.Receipt{}, err
	}
	if !validBudgetBucket(bucket) || id == "" || len(id) > 257 || decision.Actual < 0 ||
		(decision.Evidence != "provider_statement" && decision.Evidence != "confirmed_not_charged") ||
		(decision.Evidence == "confirmed_not_charged" && decision.Actual != 0) {
		return protocol.Receipt{}, ErrInvalidBudget
	}
	detail, err := json.Marshal(reconciliationDetails{bucket.Month, decision})
	if err != nil {
		return protocol.Receipt{}, err
	}
	var receipt protocol.Receipt
	err = l.db.Write(ctx, func(tx *sql.Tx) error {
		var paid sql.NullInt64
		var existing sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT actual_micros,reconcile_receipt_id FROM governance_budget_reservations
   WHERE user_id=? AND budget_month=? AND request_id=?`, bucket.UserID, bucket.Month, id).Scan(&paid, &existing)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrBudgetUnknown
		}
		if err != nil {
			return err
		}
		if paid.Valid {
			if !existing.Valid || BudgetAmount(paid.Int64) != decision.Actual {
				return ErrBudgetConflict
			}
			var raw string
			if err := tx.QueryRowContext(ctx, `SELECT payload_json FROM governance_receipts WHERE id=?`, existing.String).Scan(&raw); err != nil {
				return err
			}
			if err := json.Unmarshal([]byte(raw), &receipt); err != nil {
				return err
			}
			if receipt.ActorUserID != by.UserID || string(receipt.DetailJSON) != string(detail) {
				return ErrBudgetConflict
			}
			return nil
		}
		b, err := l.balance(ctx, tx, bucket)
		if err != nil {
			return err
		}
		if decision.Actual > BudgetAmount(math.MaxInt64)-b.Settled {
			return ErrBudgetOverflow
		}
		rid, err := protocol.NewID("rcp")
		if err != nil {
			return err
		}
		receipt = protocol.Receipt{ID: rid, ActorKind: "user", ActorUserID: by.UserID, TargetUserID: bucket.UserID, Action: "budget.reconciled", TargetRef: id, TS: time.Now().UTC(), DetailJSON: detail}
		payload, err := json.Marshal(receipt)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO governance_receipts(id,target_user_id,payload_json) VALUES (?,?,?)`, rid, bucket.UserID, string(payload)); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE governance_budget_reservations SET actual_micros=?,reconcile_receipt_id=?
   WHERE user_id=? AND budget_month=? AND request_id=?`, decision.Actual, rid, bucket.UserID, bucket.Month, id)
		return err
	})
	if err != nil {
		return protocol.Receipt{}, err
	}
	return receipt, nil
}
