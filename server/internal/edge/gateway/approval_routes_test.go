package gateway_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ihsieh31/alca-bots/server/internal/domain/policy"
	"github.com/ihsieh31/alca-bots/server/internal/edge/gateway"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

type approvalRuns struct{}

func (approvalRuns) OwnsRun(_ context.Context, p protocol.Principal, run string) error {
	if p.UserID == "member-a" && run == "run-a" {
		return nil
	}
	return policy.ErrNotFound
}

func TestHumanApprovalRoutesAuthorizeOwnerAndNoClaimEndpoint(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "approval-http.db"), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(ctx, []store.MigrationSet{policy.Migrations()}); err != nil {
		t.Fatal(err)
	}
	service := policy.NewApprovals(db, approvalRuns{})
	action, err := policy.ReviewedAction("run-a", "action-a", "preview:fixture")
	if err != nil {
		t.Fatal(err)
	}
	relay := protocol.Principal{UserID: "member-a", Capabilities: []string{policy.RequestCapability, policy.ClaimCapability}}
	a, err := service.RequestReviewed(ctx, relay, action, "preview:fixture", "Save a synthetic note")
	if err != nil {
		t.Fatal(err)
	}

	auth := newFakeAuth()
	addSession(auth, "owner", "member-a", "device-a", policy.DecisionCapability)
	auth.set("other-admin", protocol.Principal{UserID: "member-b", DeviceID: "device-b", Role: "admin",
		Capabilities: []string{policy.DecisionCapability}})
	addSession(auth, "no-capability", "member-a", "device-c")
	addSession(auth, "non-device", "member-a", "", policy.DecisionCapability, policy.ClaimCapability)
	env := newTestEnv(t, testOrigin, auth, func(t *testing.T, g *gateway.Gateway) {
		if err := gateway.RegisterApprovals(g, service); err != nil {
			t.Fatal(err)
		}
	})

	base := "/api/v1/approvals"
	item := base + "/" + a.ID
	body := `{"decision":"approved","fingerprint":"` + action.Fingerprint + `"}`
	for _, c := range []struct {
		name, method, path, token, origin, body string
		want                                    int
		expose                                  bool
	}{
		{"anonymous list", "GET", base, "", "", "", 401, false},
		{"no decision capability", "GET", item, "no-capability", "", "", 403, false},
		{"no device", "GET", item, "non-device", "", "", 403, false},
		{"other owner list", "GET", base, "other-admin", "", "", 200, false},
		{"other owner read", "GET", item, "other-admin", "", "", 404, false},
		{"own list", "GET", base, "owner", "", "", 200, true},
		{"own read", "GET", item, "owner", "", "", 200, true},
		{"anonymous cannot decide", "POST", item + "/decide", "", testOrigin, body, 401, false},
		{"wrong origin", "POST", item + "/decide", "owner", "https://other.test", body, 400, false},
		{"other owner decision", "POST", item + "/decide", "other-admin", testOrigin, body, 404, false},
		{"explicit decision required", "POST", item + "/decide", "owner", testOrigin, `{"fingerprint":"` + action.Fingerprint + `"}`, 400, false},
		{"body cannot supply user", "POST", item + "/decide", "owner", testOrigin, strings.TrimSuffix(body, "}") + `,"user_id":"member-a"}`, 400, false},
		{"digest mismatch", "POST", item + "/decide", "owner", testOrigin, strings.Replace(body, action.Fingerprint, strings.Repeat("0", 64), 1), 409, false},
		{"own decision", "POST", item + "/decide", "owner", testOrigin, body, 200, true},
		{"approved no longer pending", "GET", base, "owner", "", "", 200, false},
		{"anonymous claim has no route", "POST", item + "/claim", "", testOrigin, "", 405, false},
		{"authenticated claim has no route", "POST", item + "/claim", "owner", testOrigin, "", 405, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			req := httptest.NewRequest(c.method, c.path, strings.NewReader(c.body))
			if c.origin != "" {
				req.Header.Set("Origin", c.origin)
			}
			if c.token != "" {
				req.AddCookie(&http.Cookie{Name: gateway.SessionCookieName, Value: c.token})
			}
			req.Header.Set("Content-Type", "application/json")
			out := httptest.NewRecorder()
			env.handler.ServeHTTP(out, req)
			expose := strings.Contains(out.Body.String(), "Save a synthetic note")
			if out.Code != c.want || expose != c.expose {
				t.Fatalf("status %d, expose=%v, body=%s", out.Code, expose, out.Body.String())
			}
			if c.expose && !strings.Contains(out.Body.String(), "preview:fixture") {
				t.Fatal("preview scope absent")
			}
			if c.expose && strings.Contains(out.Body.String(), "action-a") {
				t.Fatal("internal action identifier exposed")
			}
		})
	}
	final, err := service.Get(ctx, protocol.Principal{UserID: "member-a"}, a.ID)
	if err != nil || final.State != policy.Approved {
		t.Fatalf("HTTP acted beyond human approval: %+v %v", final, err)
	}
}
