package governance

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

func TestPendingBudgetPageOrderAndReopen(t *testing.T) {
	ctx := context.Background()
	bucket := BudgetBucket{"alice", "2026-12"}
	owner := protocol.Principal{UserID: "owner", Role: "owner", Capabilities: []string{BudgetAdminCapability}}
	path := filepath.Join(t.TempDir(), "ledger.db")
	ledger := openBudgetTest(t, path)
	defer ledger.db.Close()
	for i := 52; i >= 0; i-- {
		if err := ledger.Reserve(ctx, bucket, fmt.Sprintf("run-%02d", i), 100, 1); err != nil {
			t.Fatal(err)
		}
	}
	if err := ledger.Settle(ctx, bucket, "run-00", 0); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Reserve(ctx, BudgetBucket{"alice", "2027-01"}, "other", 100, 2); err != nil {
		t.Fatal(err)
	}
	if err := ledger.db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := openBudgetTest(t, path)
	defer reopened.db.Close()
	page, err := reopened.PendingReservations(ctx, owner, bucket, "")
	if err != nil || len(page.Items) != 50 || page.NextAfter != "run-50" {
		t.Fatalf("page size=%d cursor=%q err=%v", len(page.Items), page.NextAfter, err)
	}
	for i, r := range page.Items {
		if r.RequestID != fmt.Sprintf("run-%02d", i+1) || r.Quote != 1 || r.Status != "held" {
			t.Fatalf("item %d: %+v", i, r)
		}
	}
	page2, err := reopened.PendingReservations(ctx, owner, bucket, page.NextAfter)
	if err != nil || len(page2.Items) != 2 || page2.Items[0].RequestID != "run-51" || page2.Items[1].RequestID != "run-52" || page2.NextAfter != "" {
		t.Fatalf("second page %+v err=%v", page2, err)
	}
	if _, err := reopened.PendingReservations(ctx, protocol.Principal{UserID: "admin", Role: "admin", Capabilities: []string{BudgetAdminCapability}}, bucket, ""); err == nil {
		t.Fatal("non-owner role unexpectedly listed reservations")
	}
}
