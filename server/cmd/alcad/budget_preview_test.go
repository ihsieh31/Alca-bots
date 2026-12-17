package main

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/ihsieh31/alca-bots/server/internal/domain/governance"
)

func TestBudgetAdminPreviewApp(t *testing.T) {
	ctx := context.Background()
	for _, enabled := range []bool{false, true} {
		name := "disabled"
		if enabled {
			name = "enabled"
		}
		t.Run(name, func(t *testing.T) {
			cfg := testConfig(t, "budget-"+name)
			cfg.BudgetAdminPreview = enabled
			app, err := Assemble(ctx, cfg, testDeps(cfg, &recordingLogins{}, &fakeEngine{}))
			if err != nil {
				t.Fatal(err)
			}
			defer app.Close(ctx)
			var tables int
			if err := app.db.Read(ctx).QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE name='governance_budget_reservations'`).Scan(&tables); err != nil {
				t.Fatal(err)
			}
			invite := bootstrapOwner(t, ctx, app)
			owner, err := app.directory.Owner(ctx)
			if err != nil {
				t.Fatal(err)
			}
			h := app.Handler()
			cookie := pairDevice(t, ctx, h, invite)
			bucket := governance.BudgetBucket{UserID: owner.ID, Month: "2026-12"}
			path := "/api/v1/admin/budgets/" + owner.ID + "/2026-12"
			status, _ := requestStatusWithCookie(t, ctx, h, http.MethodGet, path, cookie, nil)
			if !enabled {
				pendingStatus, _ := requestStatusWithCookie(t, ctx, h, http.MethodGet, path+"/reservations", cookie, nil)
				if tables != 0 || status != 404 || pendingStatus != 404 {
					t.Fatalf("default-off table count %d status %d", tables, status)
				}
				return
			}
			if tables != 1 || status != 200 {
				t.Fatalf("enabled table count %d status %d", tables, status)
			}
			if status, _ := requestStatusWithCookie(t, ctx, h, http.MethodGet, path, nil, nil); status != 401 {
				t.Fatalf("unauthenticated status %d", status)
			}
			ledger := governance.NewBudgetLedger(app.db)
			if err := ledger.Reserve(ctx, bucket, "local-hold", 100, 80); err != nil {
				t.Fatal(err)
			}
			pendingStatus, pendingRaw := requestStatusWithCookie(t, ctx, h, http.MethodGet, path+"/reservations", cookie, nil)
			if pendingStatus != 200 || !strings.Contains(string(pendingRaw), `"request_id":"local-hold"`) {
				t.Fatalf("pending %d %s", pendingStatus, pendingRaw)
			}
			if anonymousStatus, _ := requestStatusWithCookie(t, ctx, h, http.MethodGet, path+"/reservations", nil, nil); anonymousStatus != 401 {
				t.Fatalf("unauthenticated pending status %d", anonymousStatus)
			}
			status, raw := requestStatusWithCookie(t, ctx, h, http.MethodPost, path+"/reservations/local-hold/reconcile", cookie, map[string]any{"actual_micros": 30, "evidence": "provider_statement"})
			if status != 200 || !strings.Contains(string(raw), "budget.reconciled") {
				t.Fatalf("reconcile %d %s", status, raw)
			}
			pendingStatus, pendingRaw = requestStatusWithCookie(t, ctx, h, http.MethodGet, path+"/reservations", cookie, nil)
			if pendingStatus != 200 || !strings.Contains(string(pendingRaw), `"items":[]`) {
				t.Fatalf("settled hold listed %d %s", pendingStatus, pendingRaw)
			}
			receipts, err := governance.New(app.db, nil).Receipts(ctx, "", 100)
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, r := range receipts {
				if r.Action == "budget.reconciled" && r.ActorUserID == owner.ID {
					found = true
				}
			}
			if !found {
				t.Fatal("missing owner reconciliation receipt")
			}
			bal, err := ledger.Balance(ctx, bucket)
			if err != nil || bal.Settled != 30 || bal.Reserved != 0 {
				t.Fatalf("balance=%+v err=%v", bal, err)
			}
		})
	}
}
