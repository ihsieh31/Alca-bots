package main

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/domain/policy"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/audit"
)

// approvalAudit reads the policy outbox in order, never other policy data.
// On restart the cursor begins at zero and Audit.Append deduplicates by receipt ID.
type approvalAudit struct {
	source *policy.Approvals
	audit  *audit.Log
	mu     sync.Mutex
	cursor int64
}

func (a *approvalAudit) sync(ctx context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	for {
		rows, err := a.source.Receipts(ctx, a.cursor, 100)
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		for _, r := range rows {
			if err := a.audit.Append(ctx, r.Receipt); err != nil {
				return err
			}
			a.cursor = r.Seq
		}
	}
}

func (a *approvalAudit) run(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := a.sync(ctx); err != nil && ctx.Err() == nil {
				slog.Warn("approval audit sync will retry", "error", err)
			}
		}
	}
}
