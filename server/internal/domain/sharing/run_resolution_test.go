package sharing_test

import (
	"database/sql"
	"errors"
	"testing"

	"github.com/ihsieh31/alca-bots/server/internal/domain/sharing"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

func TestLookupRunResolution(t *testing.T) {
	f := newFixture(t)
	p := f.principal(requesterID, "member")
	spec := sampleSpec()
	spec.SourceRunID = "run_owned"
	req, err := f.requests.RequestFiles(f.ctx, p, spec)
	if err != nil {
		t.Fatal(err)
	}
	check := func(r *sharing.Requests, want sharing.RunResolutionState, wantRef string) {
		t.Helper()
		got, err := r.LookupRunResolution(f.ctx, p, req.ID, spec.SourceRunID)
		ref, ok := got.PublishedDeliveryRef()
		if err != nil || got.State() != want || ref != wantRef || ok != (wantRef != "") {
			t.Fatalf("state=%v ref=%q ok=%v err=%v; want %v %q", got.State(), ref, ok, err, want, wantRef)
		}
	}
	for _, tc := range []struct{ user, role, id, run string }{
		{ownerID, "member", req.ID, spec.SourceRunID},
		{adminID, "admin", req.ID, spec.SourceRunID},
		{requesterID, "member", req.ID, "wrong_run"},
		{requesterID, "member", "missing", spec.SourceRunID},
		{requesterID, "member", req.ID, ""},
		{"", "member", req.ID, spec.SourceRunID},
	} {
		_, err := f.requests.LookupRunResolution(f.ctx, f.principal(tc.user, tc.role), tc.id, tc.run)
		var apiErr *protocol.Error
		if !errors.As(err, &apiErr) || apiErr.Code != "not_found" {
			t.Fatalf("%+v: %v", tc, err)
		}
	}
	write := func(query string, args ...any) {
		t.Helper()
		if err := f.db.Write(f.ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(f.ctx, query, args...)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	check(f.requests, sharing.RunResolutionPending, "")
	write("UPDATE sharing_access_requests SET expires_at = '2000-01-01T00:00:00Z' WHERE id = ?", req.ID)
	check(f.requests, sharing.RunResolutionExpired, "")
	var persisted string
	if err := f.db.Read(f.ctx).QueryRowContext(f.ctx, "SELECT state FROM sharing_access_requests WHERE id = ?", req.ID).Scan(&persisted); err != nil || persisted != "pending" {
		t.Fatalf("lookup mutated request: %q %v", persisted, err)
	}
	for _, state := range []sharing.RunResolutionState{sharing.RunResolutionCancelled, sharing.RunResolutionDenied, sharing.RunResolutionExpired} {
		write("UPDATE sharing_access_requests SET state = ? WHERE id = ?", state, req.ID)
		check(f.requests, state, "")
	}
	write("INSERT INTO sharing_deliveries(id,request_id,from_user_id,to_user_id,files_json) VALUES ('dl_opaque',?,?,?,'[]')", req.ID, ownerID, requesterID)
	write("UPDATE sharing_access_requests SET state = 'approved', delivery_id = 'dl_opaque' WHERE id = ?", req.ID)
	check(f.requests, sharing.RunResolutionPending, "")
	write("UPDATE sharing_deliveries SET published_at = '2026-12-01T00:00:00Z', to_user_id = ? WHERE id = 'dl_opaque'", adminID)
	check(f.requests, sharing.RunResolutionPending, "")
	write("UPDATE sharing_deliveries SET to_user_id = ? WHERE id = 'dl_opaque'", requesterID)
	check(f.requests, sharing.RunResolutionApproved, "dl_opaque")
	if err := f.db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(f.dbPath, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	restarted := sharing.NewRequests(db, nil, nil, nil)
	check(restarted, sharing.RunResolutionApproved, "dl_opaque")
	var count int
	if err := db.Read(f.ctx).QueryRowContext(f.ctx, "SELECT COUNT(*) FROM sharing_access_receipts WHERE request_id = ? AND kind <> 'access.requested'", req.ID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("lookup added receipts: %d %v", count, err)
	}
}
