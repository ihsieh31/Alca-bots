package gateway_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/ihsieh31/alca-bots/server/internal/domain/governance"
	"github.com/ihsieh31/alca-bots/server/internal/edge/gateway"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

func TestBudgetReconciliationAuthorizationConcurrencyAndDurability(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "budget.sqlite")
	db, err := store.Open(path, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Migrate(ctx, []store.MigrationSet{governance.Migrations(), governance.BudgetMigrations()}); err != nil {
		t.Fatal(err)
	}
	l := governance.NewBudgetLedger(db)
	bucket := governance.BudgetBucket{UserID: "billable", Month: "2026-12"}
	if err := l.Reserve(ctx, bucket, "synthetic", 100, 100); err != nil {
		t.Fatal(err)
	}
	auth := newFakeAuth()
	auth.set("admin", protocol.Principal{Role: "admin", UserID: "admin", Capabilities: []string{"admin.manage"}})
	auth.set("owner", protocol.Principal{Role: "owner", UserID: "owner", Capabilities: []string{"admin.manage"}})
	addSession(auth, "member", "billable", "device")
	addSession(auth, "member-with-cap", "billable", "device", "admin.manage")
	env := newTestEnv(t, testOrigin, auth, func(t *testing.T, g *gateway.Gateway) {
		if err := gateway.RegisterBudgetAdministration(g, l); err != nil {
			t.Fatal(err)
		}
	})
	base := "/api/v1/admin/budgets/billable/2026-12"
	post := func(token, origin, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, base+"/reservations/synthetic/reconcile", strings.NewReader(body))
		r.Header.Set("Origin", origin)
		r.AddCookie(&http.Cookie{Name: gateway.SessionCookieName, Value: token})
		w := httptest.NewRecorder()
		env.handler.ServeHTTP(w, r)
		return w
	}
	body := `{"actual_micros":35,"evidence":"provider_statement"}`
	if w := post("admin", testOrigin, body); w.Code != 403 {
		t.Fatalf("admin without ownership got %d", w.Code)
	}
	if w := post("member", testOrigin, body); w.Code != 403 {
		t.Fatalf("member got %d", w.Code)
	}
	if w := post("member-with-cap", testOrigin, body); w.Code != 403 {
		t.Fatalf("non-admin role got %d", w.Code)
	}
	if w := post("owner", "https://other.test", body); w.Code != 400 {
		t.Fatalf("invalid origin got %d", w.Code)
	}
	if w := post("owner", testOrigin, `{"evidence":"confirmed_not_charged"}`); w.Code != 400 {
		t.Fatalf("missing explicit amount got %d", w.Code)
	}
	for _, token := range []string{"member", "member-with-cap", "admin"} {
		if w := doRequest(env.handler, http.MethodGet, base+"/reservations", testOrigin, token); w.Code != 403 {
			t.Fatalf("non-owner pending got %d", w.Code)
		}
	}
	var group sync.WaitGroup
	responses := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		group.Add(1)
		go func() { defer group.Done(); responses <- post("owner", testOrigin, body) }()
	}
	group.Wait()
	close(responses)
	var id string
	for w := range responses {
		if w.Code != 200 {
			t.Fatalf("reconcile got %d %s", w.Code, w.Body)
		}
		var r protocol.Receipt
		if err := json.Unmarshal(w.Body.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		if r.ID == "" || (id != "" && r.ID != id) || r.ActorUserID != "owner" || r.Action != "budget.reconciled" {
			t.Fatalf("unexpected receipt %+v", r)
		}
		id = r.ID
	}
	if w := post("owner", testOrigin, `{"actual_micros":0,"evidence":"confirmed_not_charged"}`); w.Code != 409 {
		t.Fatalf("changed decision got %d", w.Code)
	}
	if w := doRequest(env.handler, http.MethodGet, base, testOrigin, "owner"); w.Code != 200 || !strings.Contains(w.Body.String(), `"settled_micros":35`) {
		t.Fatalf("bad report %d %s", w.Code, w.Body)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := store.Open(path, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	got, err := governance.New(reopened, nil).Receipts(ctx, "", 10)
	if err != nil || len(got) != 1 || got[0].ID != id || got[0].TargetUserID != "billable" {
		t.Fatalf("persisted receipts: %+v (%v)", got, err)
	}
}
