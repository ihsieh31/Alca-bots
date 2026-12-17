package sharing_test

import (
	"context"
	"database/sql"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/domain/sharing"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

type grantTestFiles struct {
	calls       int
	owner, path string
}

func (f *grantTestFiles) OpenGrantSource(_ context.Context, p protocol.Principal, owner, path string) (io.ReadCloser, error) {
	f.calls++
	if p.UserID != owner {
		panic("incorrect owner principal")
	}
	f.owner, f.path = owner, path
	return io.NopCloser(strings.NewReader("approved bytes")), nil
}

func TestStandingGrantOwnerScopeAndRevocation(t *testing.T) {
	fx := newDecisionFixture(t)
	owner := fx.principal(ownerID, "member")
	owner.DeviceID = "dev_owner"
	requester := fx.principal(requesterID, "member")
	requester.DeviceID = "dev_requester"
	admin := fx.principal(adminID, "admin")
	admin.DeviceID = "dev_admin"
	logical := "library/team/report.txt"
	spec := sharing.GrantSpec{Mode: "standing", Paths: []string{logical}}
	if _, err := fx.requests.IssueGrant(fx.ctx, owner, fx.request.ID, spec); err == nil {
		t.Fatal("pending request granted access")
	}
	if _, err := fx.decisions.DecideRequest(fx.ctx, owner, fx.request.ID, decisionSpec()); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.requests.IssueGrant(fx.ctx, admin, fx.request.ID, spec); err == nil {
		t.Fatal("admin overrode owner consent")
	}
	wider := sharing.GrantSpec{Mode: "standing", Paths: []string{"library/team"}}
	if _, err := fx.requests.IssueGrant(fx.ctx, owner, fx.request.ID, wider); err == nil {
		t.Fatal("non-exact path accepted")
	}
	g, err := fx.requests.IssueGrant(fx.ctx, owner, fx.request.ID, spec)
	if err != nil {
		t.Fatal(err)
	}
	// Recreate the service to prove the access decision lives in SQLite.
	reopened := sharing.NewRequests(fx.db, fx.users, fx.runs, fx.bus.For("sharing"))
	retry, err := reopened.IssueGrant(fx.ctx, owner, fx.request.ID, spec)
	if err != nil || retry.ID != g.ID {
		t.Fatalf("retry=%+v (%v)", retry, err)
	}

	f := &grantTestFiles{}
	for _, tc := range []struct {
		p    protocol.Principal
		path string
	}{
		{admin, logical}, {fx.principal(requesterID, "member"), logical}, {requester, logical + ".bak"}, {requester, "library/team/../private/report.txt"},
	} {
		if _, err := reopened.OpenGrantedFile(fx.ctx, tc.p, g.ID, tc.path, f); err == nil {
			t.Fatalf("out of scope read: %+v", tc)
		}
	}
	if f.calls != 0 {
		t.Fatal("opened a file before authorization")
	}
	rd, err := reopened.OpenGrantedFile(fx.ctx, requester, g.ID, logical, f)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(rd)
	_ = rd.Close()
	if err != nil || string(b) != "approved bytes" || f.owner != ownerID || f.path != logical {
		t.Fatalf("read=%q from %s: %v", b, f.owner, err)
	}
	if err := reopened.RevokeGrant(fx.ctx, admin, g.ID); err == nil {
		t.Fatal("admin revoked owner grant")
	}
	for range 2 {
		if err := reopened.RevokeGrant(fx.ctx, owner, g.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := reopened.OpenGrantedFile(fx.ctx, requester, g.ID, logical, f); err == nil || f.calls != 1 {
		t.Fatal("revoked grant opened a file")
	}
	for _, action := range []string{"grant.issued", "grant.fetch_authorized", "grant.revoked"} {
		if n := countReceipts(t, fx, action); n != 1 {
			t.Fatalf("%s receipts = %d", action, n)
		}
	}
}

func TestTemporaryGrantExpiresBeforeOpening(t *testing.T) {
	fx := newDecisionFixture(t)
	owner := fx.principal(ownerID, "member")
	owner.DeviceID = "dev_owner"
	requester := fx.principal(requesterID, "member")
	requester.DeviceID = "dev_requester"
	if _, err := fx.decisions.DecideRequest(fx.ctx, owner, fx.request.ID, decisionSpec()); err != nil {
		t.Fatal(err)
	}
	logical := "library/team/report.txt"
	expiry := time.Now().UTC().Add(24 * time.Hour).Truncate(time.Second)
	g, err := fx.requests.IssueGrant(fx.ctx, owner, fx.request.ID, sharing.GrantSpec{Mode: "until", Paths: []string{logical}, ExpiresAt: expiry})
	if err != nil || !g.ExpiresAt.Equal(expiry) {
		t.Fatalf("temporary grant=%+v (%v)", g, err)
	}
	// Move the stored dates together, preserving the schema validity invariant.
	err = fx.db.Write(fx.ctx, func(tx *sql.Tx) error {
		now := time.Now().Unix()
		_, err := tx.Exec(`UPDATE sharing_file_grants SET created_unix=?,expires_unix=? WHERE id=?`, now-10, now-1, g.ID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	f := &grantTestFiles{}
	if _, err := fx.requests.OpenGrantedFile(fx.ctx, requester, g.ID, logical, f); err == nil || f.calls != 0 {
		t.Fatal("expired grant opened a file")
	}
	if n := countReceipts(t, fx, "grant.fetch_authorized"); n != 0 {
		t.Fatalf("expired grant recorded %d successful authorizations", n)
	}
}
