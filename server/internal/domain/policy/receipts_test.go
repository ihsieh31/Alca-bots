package policy

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

func TestDecideCommitsOnlyWithReceipt(t *testing.T) {
	ctx := context.Background()
	s, db, _ := setup(t)
	a := testAction()
	r := request(t, s, a)
	if err := db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `CREATE TRIGGER reject_decision_receipt
			BEFORE INSERT ON policy_approval_receipts
			WHEN NEW.state='approved' BEGIN SELECT RAISE(ABORT,'test receipt failure'); END`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Decide(ctx, alice, r.ID, a.Fingerprint, Approved); err == nil {
		t.Fatal("reported success despite receipt failure")
	}
	got, err := s.Get(ctx, alice, r.ID)
	if err != nil || got.State != Pending {
		t.Fatalf("decision unexpectedly committed: %+v %v", got, err)
	}
	list, err := s.Receipts(ctx, 0, 20)
	if err != nil || len(list) != 1 || list[0].Receipt.Action != "approval.requested" {
		t.Fatalf("unexpected receipts: %+v %v", list, err)
	}
}

func TestReceiptCursorAcrossRestartAndRetries(t *testing.T) {
	ctx := context.Background()
	s, db, path := setup(t)
	a := testAction()
	r := request(t, s, a)
	confirm(t, s, r)
	confirm(t, s, r)
	const key = "sensitive-key-not-for-audit"
	for i := range 2 {
		got, err := s.Claim(ctx, relay, r.ID, a, key)
		if err != nil || got.First != (i == 0) {
			t.Fatalf("claim: %+v %v", got, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, _ = openAt(t, path)
	if _, err := s.Finish(ctx, relay, r.ID, a, key, Unknown); err != nil {
		t.Fatal(err)
	}
	first, err := s.Receipts(ctx, 0, 2)
	if err != nil || len(first) != 2 {
		t.Fatalf("first page: %+v, %v", first, err)
	}
	second, err := s.Receipts(ctx, first[1].Seq, 2)
	if err != nil || len(second) != 2 {
		t.Fatalf("second page: %+v, %v", second, err)
	}
	got := append(first, second...)
	for i, state := range []State{Pending, Approved, Claimed, Unknown} {
		entry := got[i]
		if i > 0 && got[i-1].Seq >= entry.Seq {
			t.Fatalf("unstable cursor: %+v", got)
		}
		if entry.Receipt.TargetRef != r.ID || entry.Receipt.TargetUserID != alice.UserID ||
			!strings.Contains(string(entry.Receipt.DetailJSON), string(state)) {
			t.Fatalf("receipt not bound to approval state and owner: %+v", entry)
		}
		for _, private := range []string{key, r.Summary, a.Fingerprint, alice.DeviceID} {
			if strings.Contains(string(entry.Receipt.DetailJSON), private) {
				t.Fatal("sensitive detail leaked into receipt")
			}
		}
	}
	if got[1].Receipt.ActorKind != "user" || got[1].Receipt.ActorUserID != alice.UserID {
		t.Fatalf("missing approval actor: %+v", got[1])
	}
	tail, err := s.Receipts(ctx, got[3].Seq, 2)
	if err != nil || len(tail) != 0 {
		t.Fatalf("duplicate receipt: %+v %v", tail, err)
	}
}

func TestListPendingChecksOwnerAndDevice(t *testing.T) {
	ctx := context.Background()
	s, _, _ := setup(t)
	a := request(t, s, testAction())
	list, err := s.ListPending(ctx, alice)
	if err != nil || len(list) != 1 || list[0].ID != a.ID {
		t.Fatalf("owner list: %+v %v", list, err)
	}
	list, err = s.ListPending(ctx, bob)
	if err != nil || len(list) != 0 {
		t.Fatalf("other list: %+v %v", list, err)
	}
	if _, err := s.ListPending(ctx, protocol.Principal{UserID: alice.UserID,
		Capabilities: []string{DecisionCapability}}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("accepted non-device listing: %v", err)
	}
	confirm(t, s, a)
	list, err = s.ListPending(ctx, alice)
	if err != nil || len(list) != 0 {
		t.Fatalf("approved item still pending: %+v %v", list, err)
	}
}
