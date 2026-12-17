package main

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/ihsieh31/alca-bots/server/internal/domain/identity"
	"github.com/ihsieh31/alca-bots/server/internal/domain/policy"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/audit"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

type syntheticApprovalRun string

func (r syntheticApprovalRun) OwnsRun(_ context.Context, p protocol.Principal, id string) error {
	if id != "synthetic-run" || p.UserID != string(r) {
		return policy.ErrNotFound
	}
	return nil
}

func TestOptionalActionApprovalComposition(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		enabled bool
	}{{"default-off", false}, {"explicit-on", true}} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig(t, tc.name)
			cfg.EnableActionApprovals = tc.enabled
			app, err := Assemble(ctx, cfg, testDeps(cfg, &recordingLogins{}, &testEngine{}))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = app.Close(ctx) })
			ownerCookie := pairDevice(t, ctx, app.Handler(), bootstrapOwner(t, ctx, app))
			owner, err := app.directory.Owner(ctx)
			if err != nil {
				t.Fatal(err)
			}
			const endpoint = "/api/v1/approvals"
			if !tc.enabled {
				var name string
				err := app.db.Read(ctx).QueryRowContext(ctx, "SELECT name FROM sqlite_master WHERE name='policy_approvals'").Scan(&name)
				if !errors.Is(err, sql.ErrNoRows) || app.approvalAudit != nil {
					t.Fatalf("preview active by default: %q %v", name, err)
				}
				status, _ := requestStatusWithCookie(t, ctx, app.Handler(), http.MethodGet, endpoint, ownerCookie, nil)
				if status == http.StatusOK {
					t.Fatal("owner approval route active by default")
				}
				return
			}
			// Seed one synthetic request with a trusted caller and the real preview database.
			seed := policy.NewApprovals(app.db, syntheticApprovalRun(owner.ID))
			action := policy.Action{RunID: "synthetic-run", ActionID: "test-action", Kind: "record.note", Fingerprint: policy.Fingerprint("record.note", []byte("note"))}
			approval, err := seed.Request(ctx, protocol.Principal{UserID: owner.ID, Capabilities: []string{policy.RequestCapability}}, action, "preview fixture")
			if err != nil {
				t.Fatal(err)
			}
			resource := endpoint + "/" + approval.ID
			decision := map[string]string{"decision": "approved", "fingerprint": action.Fingerprint}
			status, _ := requestStatusWithCookie(t, ctx, app.Handler(), http.MethodPost, resource+"/decide", nil, decision)
			if status != http.StatusUnauthorized {
				t.Fatalf("anonymous decision: %d", status)
			}
			member, err := app.directory.CreateUser(ctx, identity.ServicePrincipal("control"), protocol.UserSpec{
				Name: "reviewer", DisplayName: "Reviewer", ClientID: "approval-preview-reviewer", Role: "member",
			})
			if err != nil {
				t.Fatal(err)
			}
			sessions := identity.NewSessions(app.db, app.directory, app.events.For("identity"))
			ownerPrincipal, err := sessions.AuthenticateDevice(ctx, ownerCookie.Value)
			if err != nil {
				t.Fatal(err)
			}
			invite, err := sessions.IssuePairCode(ctx, ownerPrincipal, member.ID, "invite")
			if err != nil {
				t.Fatal(err)
			}
			memberCookie := pairDevice(t, ctx, app.Handler(), invite.Code)
			for _, method := range []string{http.MethodGet, http.MethodPost} {
				path := resource
				if method == http.MethodPost {
					path += "/decide"
				}
				status, _ := requestStatusWithCookie(t, ctx, app.Handler(), method, path, memberCookie, decision)
				if status != http.StatusNotFound {
					t.Fatalf("other member %s returned %d", method, status)
				}
			}
			body := requestJSON(t, ctx, app.Handler(), http.MethodPost, resource+"/decide", ownerCookie, decision)
			if !strings.Contains(string(body), `"state":"approved"`) {
				t.Fatalf("decision: %s", body)
			}
			for range 2 {
				recovered := &approvalAudit{source: seed, audit: audit.New(app.db, nil)}
				if err := recovered.sync(ctx); err != nil {
					t.Fatal(err)
				}
			}
			entries, _, err := audit.New(app.db, nil).ListByTarget(ctx, owner.ID, 0, 200)
			if err != nil {
				t.Fatal(err)
			}
			var actions []string
			for _, entry := range entries {
				if entry.TargetRef == approval.ID {
					actions = append(actions, entry.Action)
				}
			}
			if strings.Join(actions, ",") != "approval.requested,approval.approved" {
				t.Fatalf("out-of-order or duplicate receipts: %v", actions)
			}
		})
	}
}
