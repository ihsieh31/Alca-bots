package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ihsieh31/alca-bots/server/internal/domain/identity"
	"github.com/ihsieh31/alca-bots/server/internal/domain/sharing"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

func TestAppOptionalFileGrants(t *testing.T) {
	ctx := context.Background()
	cfg := testConfig(t, "grants")
	accounts := &fakeAccounts{dataDir: cfg.DataDir}
	open := func() *App {
		t.Helper()
		deps := testDeps(cfg, &recordingLogins{}, &testEngine{})
		deps.Accounts = accounts
		deps.FS = e2eFS{}
		app, err := Assemble(ctx, cfg, deps)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = app.Close(ctx) })
		return app
	}
	assertTable := func(app *App, want int) {
		t.Helper()
		var count int
		err := app.db.Read(ctx).QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE name='sharing_file_grants' AND type='table'`).Scan(&count)
		if err != nil || count != want {
			t.Fatalf("grant tables=%d want %d: %v", count, want, err)
		}
	}
	initial := open()
	ownerCookie := pairDevice(t, ctx, initial.Handler(), bootstrapOwner(t, ctx, initial))
	assertTable(initial, 0)
	if code, _ := requestStatusWithCookie(t, ctx, initial.Handler(), http.MethodGet, "/api/v1/grants", ownerCookie, nil); code != http.StatusNotFound {
		t.Fatalf("disabled route returned %d", code)
	}
	if err := initial.Close(ctx); err != nil {
		t.Fatal(err)
	}

	cfg.EnableFileGrants = true
	app := open()
	assertTable(app, 1)
	handler := app.Handler()
	owner, err := app.directory.Owner(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ownerPrincipal := protocol.Principal{UserID: owner.ID, Role: "owner", Capabilities: []string{"admin.manage"}}
	member, err := app.directory.CreateUser(ctx, identity.ServicePrincipal("control"), protocol.UserSpec{
		Name: "recipient", DisplayName: "Recipient", ClientID: "grants-member", Role: "member",
	})
	if err != nil {
		t.Fatal(err)
	}
	sessions := identity.NewSessions(app.db, app.directory, app.events.For("identity"))
	invite, err := sessions.IssuePairCode(ctx, ownerPrincipal, member.ID, "invite")
	if err != nil {
		t.Fatal(err)
	}
	readerCookie := pairDevice(t, ctx, handler, invite.Code)
	logical := "library/team/grants.txt"
	const content = "owner selected contents"
	if _, err := app.library.Upload(ctx, ownerPrincipal, logical, strings.NewReader(content), int64(len(content))); err != nil {
		t.Fatal(err)
	}

	raw := requestWithCookie(t, ctx, handler, http.MethodPost, "/api/v1/access-requests", readerCookie, protocol.RequestSpec{
		ClientID: "app-grant", OwnerUserID: owner.ID, Description: "note", Reason: "review", Paths: []string{logical},
	})
	var access protocol.AccessRequest
	if err := json.Unmarshal(raw, &access); err != nil || access.ID == "" {
		t.Fatalf("request: %s (%v)", raw, err)
	}
	// Restore the synthetic published inbox directory for t.TempDir cleanup.
	t.Cleanup(func() {
		_ = os.Chmod(filepath.Join(cfg.DataDir, "homes", member.Name, "inbox", owner.ID, access.ID), 0o700)
	})
	route := "/api/v1/access-requests/" + access.ID
	requestWithCookie(t, ctx, handler, http.MethodPost, route+"/decide", ownerCookie, protocol.Decision{
		ClientID: "app-grant-approval", Mode: "once", Approve: true, Selection: []string{logical},
	})
	spec := sharing.GrantSpec{Mode: "standing", Paths: []string{logical}}
	if code, _ := requestStatusWithCookie(t, ctx, handler, http.MethodPost, route+"/grants", readerCookie, spec); code != http.StatusNotFound {
		t.Fatalf("requester issue returned %d", code)
	}
	raw = requestWithCookie(t, ctx, handler, http.MethodPost, route+"/grants", ownerCookie, spec)
	var grant sharing.FileGrant
	if err := json.Unmarshal(raw, &grant); err != nil || grant.ID == "" {
		t.Fatalf("grant: %s (%v)", raw, err)
	}
	path := "/api/v1/grants/" + grant.ID
	if raw := requestWithCookie(t, ctx, handler, http.MethodGet, path+"/file?path="+logical, readerCookie, nil); string(raw) != content {
		t.Fatalf("grant file=%q", raw)
	}
	if code, _ := requestStatusWithCookie(t, ctx, handler, http.MethodDelete, path, ownerCookie, nil); code != http.StatusNoContent {
		t.Fatalf("owner revoke returned %d", code)
	}
	if code, _ := requestStatusWithCookie(t, ctx, handler, http.MethodGet, path+"/file?path="+logical, readerCookie, nil); code != http.StatusNotFound {
		t.Fatalf("revoked read returned %d", code)
	}
}
