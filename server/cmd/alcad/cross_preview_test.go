package main

import (
	"context"
	"net/http"
	"testing"
)

func TestOptionalPreviewsCoexistInOneApp(t *testing.T) {
	ctx := context.Background()
	cfg := testConfig(t, "cross-preview")
	deps := testDeps(cfg, &recordingLogins{}, &testEngine{})
	open := func() *App {
		t.Helper()
		a, err := Assemble(ctx, cfg, deps)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = a.Close(ctx) })
		return a
	}
	// Start with an ordinary M1 database and an already paired device.
	app := open()
	invite := bootstrapOwner(t, ctx, app)
	owner, err := app.directory.Owner(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cookie := pairDevice(t, ctx, app.Handler(), invite)
	cases := []struct{ name, table, path string }{
		{"M2 groups", "orchestrator_handoffs", "/api/v1/preview/bots"},
		{"M3 budget", "governance_budget_reservations", "/api/v1/admin/budgets/" + owner.ID + "/2026-12"},
		{"M4 grants", "sharing_file_grants", "/api/v1/grants"},
		{"M5 approvals", "policy_approvals", "/api/v1/approvals"},
	}
	assert := func(app *App, count, status int) {
		t.Helper()
		for _, endpoint := range cases {
			var got int
			err := app.db.Read(ctx).QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?", endpoint.table).Scan(&got)
			if err != nil || got != count {
				t.Errorf("%s table count = %d, err = %v; expected %d", endpoint.name, got, err, count)
			}
			code, raw := requestStatusWithCookie(t, ctx, app.Handler(), http.MethodGet, endpoint.path, cookie, nil)
			if code != status {
				t.Errorf("%s route = %d (%s); expected %d", endpoint.name, code, raw, status)
			}
			if status == http.StatusOK {
				anon, _ := requestStatusWithCookie(t, ctx, app.Handler(), http.MethodGet, endpoint.path, nil, nil)
				if anon != http.StatusUnauthorized {
					t.Errorf("%s anonymous = %d; expected 401", endpoint.name, anon)
				}
			}
		}
	}
	assert(app, 0, http.StatusNotFound)
	if err := app.Close(ctx); err != nil {
		t.Fatal(err)
	}
	cfg.GroupPreview, cfg.BudgetAdminPreview, cfg.EnableFileGrants, cfg.EnableActionApprovals = true, true, true, true
	app = open()
	assert(app, 1, http.StatusOK)
	if status, raw := requestStatusWithCookie(t, ctx, app.Handler(), http.MethodGet, "/api/v1/rooms", cookie, nil); status != http.StatusOK {
		t.Fatalf("original M1 rooms route = %d (%s)", status, raw)
	}
}
