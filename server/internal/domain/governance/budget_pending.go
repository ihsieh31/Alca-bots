package governance

import (
	"context"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

const pendingPageSize = 50

type PendingBudgetReservation struct {
	RequestID string       `json:"request_id"`
	Quote     BudgetAmount `json:"quote_micros"`
	Status    string       `json:"status"`
}

type PendingBudgetPage struct {
	Items     []PendingBudgetReservation `json:"items"`
	NextAfter string                     `json:"next_after,omitempty"`
}

// PendingReservations lists held money only. An unsettled row is not proof
// that an upstream attempt stopped or that a provider billed anything.
func (l *BudgetLedger) PendingReservations(ctx context.Context, by protocol.Principal, bucket BudgetBucket, after string) (PendingBudgetPage, error) {
	if err := requireBudgetAdmin(by); err != nil {
		return PendingBudgetPage{}, err
	}
	if !validBudgetBucket(bucket) || len(after) > 257 {
		return PendingBudgetPage{}, ErrInvalidBudget
	}
	rows, err := l.db.Read(ctx).QueryContext(ctx, `SELECT request_id,quote_micros
 FROM governance_budget_reservations
 WHERE user_id=? AND budget_month=? AND actual_micros IS NULL AND request_id>?
 ORDER BY request_id ASC LIMIT ?`, bucket.UserID, bucket.Month, after, pendingPageSize+1)
	if err != nil {
		return PendingBudgetPage{}, err
	}
	defer rows.Close()
	page := PendingBudgetPage{Items: make([]PendingBudgetReservation, 0, pendingPageSize)}
	for rows.Next() {
		var item PendingBudgetReservation
		if err := rows.Scan(&item.RequestID, &item.Quote); err != nil {
			return PendingBudgetPage{}, err
		}
		if len(page.Items) == pendingPageSize {
			page.NextAfter = page.Items[pendingPageSize-1].RequestID
			break
		}
		item.Status = "held"
		page.Items = append(page.Items, item)
	}
	if err := rows.Err(); err != nil {
		return PendingBudgetPage{}, err
	}
	return page, nil
}
