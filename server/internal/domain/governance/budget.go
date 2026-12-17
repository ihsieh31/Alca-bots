package governance

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"io/fs"
	"math"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
)

// BudgetAmount represents a nonnegative cost in integer millionths of USD.
type BudgetAmount int64

// BudgetBucket fixes the accounting period when a request is admitted, so a
// response arriving after month-end still settles against its original period.
type BudgetBucket struct {
	UserID string
	Month  string // canonical UTC YYYY-MM, assigned by the caller at admission
}

type BudgetBalance struct {
	Settled  BudgetAmount
	Reserved BudgetAmount
}

var (
	ErrInvalidBudget         = errors.New("invalid budget argument")
	ErrBudgetAlreadyAdmitted = errors.New("budget request already admitted; do not forward again")
	ErrBudgetExceeded        = errors.New("budget exhausted")
	ErrBudgetConflict        = errors.New("budget operation conflicts with existing request")
	ErrBudgetUnknown         = errors.New("budget reservation not found")
	ErrBudgetOverflow        = errors.New("budget amount overflow")
)

//go:embed budgetschema/schema/*.sql
var budgetSchema embed.FS

// BudgetMigrations is enabled separately in M3; M1 assembly does not open it.
func BudgetMigrations() store.MigrationSet {
	root, err := fs.Sub(budgetSchema, "budgetschema")
	if err != nil {
		panic(err)
	}
	return store.MigrationSet{Module: "governance", Layer: 2, FS: root}
}

// BudgetLedger owns the M3 SQLite reservations. This internal service is for
// the coordinator; the caller derives the bucket from the authenticated user,
// supplies a policy limit, and persists the original UTC month and request ID
// before forwarding. It is not a public route and is not wired into M1.
type BudgetLedger struct{ db *store.DB }

func NewBudgetLedger(db *store.DB) *BudgetLedger { return &BudgetLedger{db: db} }

// Reserve atomically checks the current limit and inserts a hold. Only nil
// grants a new admission; an identical retry never grants a second forward.
func (l *BudgetLedger) Reserve(ctx context.Context, bucket BudgetBucket, id string, limit, quote BudgetAmount) error {
	if !validBudgetBucket(bucket) || id == "" || limit < 0 || quote <= 0 {
		return ErrInvalidBudget
	}
	return l.db.Write(ctx, func(tx *sql.Tx) error {
		var existing BudgetAmount
		err := tx.QueryRowContext(ctx, "SELECT quote_micros FROM governance_budget_reservations WHERE user_id = ? AND budget_month = ? AND request_id = ?", bucket.UserID, bucket.Month, id).Scan(&existing)
		switch {
		case err == nil:
			if existing != quote {
				return ErrBudgetConflict
			}
			return ErrBudgetAlreadyAdmitted
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		b, err := l.balance(ctx, tx, bucket)
		if err != nil {
			return err
		}
		if b.Settled > limit || b.Reserved > limit-b.Settled || quote > limit-b.Settled-b.Reserved {
			return ErrBudgetExceeded
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO governance_budget_reservations(user_id,budget_month,request_id,quote_micros) VALUES (?,?,?,?)", bucket.UserID, bucket.Month, id, quote)
		return err
	})
}

// Settle uses the original bucket and records the actual charge once,
// including provider overruns. Subsequent admissions account for the overrun.
func (l *BudgetLedger) Settle(ctx context.Context, bucket BudgetBucket, id string, actual BudgetAmount) error {
	if !validBudgetBucket(bucket) || id == "" || actual < 0 {
		return ErrInvalidBudget
	}
	return l.db.Write(ctx, func(tx *sql.Tx) error {
		var prior sql.NullInt64
		err := tx.QueryRowContext(ctx, "SELECT actual_micros FROM governance_budget_reservations WHERE user_id = ? AND budget_month = ? AND request_id = ?", bucket.UserID, bucket.Month, id).Scan(&prior)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrBudgetUnknown
		}
		if err != nil {
			return err
		}
		if prior.Valid {
			if BudgetAmount(prior.Int64) != actual {
				return ErrBudgetConflict
			}
			return nil
		}
		b, err := l.balance(ctx, tx, bucket)
		if err != nil {
			return err
		}
		if actual > BudgetAmount(math.MaxInt64)-b.Settled {
			return ErrBudgetOverflow
		}
		_, err = tx.ExecContext(ctx, "UPDATE governance_budget_reservations SET actual_micros = ? WHERE user_id = ? AND budget_month = ? AND request_id = ?", actual, bucket.UserID, bucket.Month, id)
		return err
	})
}

// Release finalizes a known uncharged request. An unknown upstream outcome
// must remain held for explicit reconciliation.
func (l *BudgetLedger) Release(ctx context.Context, bucket BudgetBucket, id string) error {
	return l.Settle(ctx, bucket, id, 0)
}

type budgetQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (l *BudgetLedger) balance(ctx context.Context, q budgetQueryer, bucket BudgetBucket) (BudgetBalance, error) {
	var b BudgetBalance
	err := q.QueryRowContext(ctx, `SELECT coalesce(sum(actual_micros),0),
 coalesce(sum(CASE WHEN actual_micros IS NULL THEN quote_micros ELSE 0 END),0)
 FROM governance_budget_reservations WHERE user_id = ? AND budget_month = ?`,
		bucket.UserID, bucket.Month).Scan(&b.Settled, &b.Reserved)
	return b, err
}
func (l *BudgetLedger) Balance(ctx context.Context, bucket BudgetBucket) (BudgetBalance, error) {
	if !validBudgetBucket(bucket) {
		return BudgetBalance{}, ErrInvalidBudget
	}
	return l.balance(ctx, l.db.Read(ctx), bucket)
}

func validBudgetBucket(bucket BudgetBucket) bool {
	if bucket.UserID == "" {
		return false
	}
	month, err := time.Parse("2006-01", bucket.Month)
	return err == nil && month.Format("2006-01") == bucket.Month
}
