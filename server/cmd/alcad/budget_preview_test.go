package main

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/ihsieh31/alca-bots/server/internal/domain/governance"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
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

func TestPriceCatalogPreviewAppReopen(t *testing.T) {
	ctx := context.Background()
	cfg := testConfig(t, "price-preview")
	boot := func(enabled bool) *App {
		t.Helper()
		cfg.BudgetAdminPreview = enabled
		app, err := Assemble(ctx, cfg, testDeps(cfg, &recordingLogins{}, &fakeEngine{}))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = app.Close(ctx) })
		return app
	}
	closeApp := func(a *App) {
		t.Helper()
		if err := a.Close(ctx); err != nil {
			t.Fatal(err)
		}
	}
	checkTables := func(a *App, want int) {
		t.Helper()
		var count int
		if err := a.db.Read(ctx).QueryRowContext(ctx,
			"SELECT count(*) FROM sqlite_master WHERE type='table' AND name='governance_prices'").Scan(&count); err != nil || count != want {
			t.Fatalf("catalog tables=%d want=%d err=%v", count, want, err)
		}
	}
	a := boot(false)
	checkTables(a, 0)
	closeApp(a)
	a = boot(true)
	checkTables(a, 1)
	by := protocol.Principal{UserID: "owner", Role: "owner", Capabilities: []string{governance.BudgetAdminCapability}}
	key := governance.PriceKey{Provider: "fixture", Model: "model"}
	rate := governance.TokenRates{Input: 1, Output: 2, Cached: 3}
	cookie := pairDevice(t, ctx, a.Handler(), bootstrapOwner(t, ctx, a))
	const path = "/api/v1/admin/draft-rates?provider=fixture&model=model"
	body := map[string]string{"input": "1", "output": "2", "cached": "3", "acknowledge": "local_forecast_only"}
	if code, raw := requestStatusWithCookie(t, ctx, a.Handler(), "PUT", path, cookie, body); code != 200 {
		t.Fatalf("write %d %s", code, raw)
	}
	closeApp(a)
	a = boot(false)
	checkTables(a, 1)
	for method, want := range map[string]int{"GET": 404, "PUT": 405} {
		if code, raw := requestStatusWithCookie(t, ctx, a.Handler(), method, path, cookie, body); code != want || strings.Contains(string(raw), "draft_rate_not_configured") {
			t.Fatalf("disabled %s %d %s", method, code, raw)
		}
	}
	closeApp(a)
	a = boot(true)
	if code, raw := requestStatusWithCookie(t, ctx, a.Handler(), "GET", path, cookie, nil); code != 200 || !strings.Contains(string(raw), `"cached":"3"`) {
		t.Fatalf("reopen %d %s", code, raw)
	}
	if got, err := governance.NewPriceCatalog(a.db).Get(ctx, by, key); err != nil || got != rate {
		t.Fatalf("catalog rate=%+v want=%+v err=%v", got, rate, err)
	}
}
