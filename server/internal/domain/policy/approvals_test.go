package policy

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

type runOwners map[string]string

func (rs runOwners) OwnsRun(_ context.Context, p protocol.Principal, runID string) error {
	if rs[runID] != p.UserID {
		return ErrNotFound
	}
	return nil
}

var (
	alice = protocol.Principal{UserID: "alice", DeviceID: "phone-alice", Capabilities: []string{DecisionCapability}}
	bob   = protocol.Principal{UserID: "bob", DeviceID: "phone-bob", Capabilities: []string{DecisionCapability}}
	relay = protocol.Principal{UserID: "alice", Capabilities: []string{RequestCapability, ClaimCapability}}
)

func setup(t *testing.T) (*Approvals, *store.DB, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "approvals.db")
	s, db := openAt(t, path)
	return s, db, path
}

func openAt(t *testing.T, path string) (*Approvals, *store.DB) {
	t.Helper()
	db, err := store.Open(path, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(context.Background(), []store.MigrationSet{Migrations()}); err != nil {
		t.Fatal(err)
	}
	return NewApprovals(db, runOwners{"run-a": "alice", "run-b": "bob"}), db
}

func testAction() Action {
	a, err := ReviewedAction("run-a", "action-a", "preview:fixture")
	if err != nil {
		panic(err)
	}
	return a
}

func request(t *testing.T, s *Approvals, action Action) Approval {
	t.Helper()
	result, err := s.RequestReviewed(context.Background(), relay, action, "preview:fixture", "Save this fixture note")
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func confirm(t *testing.T, s *Approvals, r Approval) {
	t.Helper()
	got, err := s.Decide(context.Background(), alice, r.ID, r.Action.Fingerprint, Approved)
	if err != nil || got.State != Approved {
		t.Fatalf("approve: got %s, err %v", got.State, err)
	}
}

func TestApprovalIdempotencyAndBinding(t *testing.T) {
	ctx := context.Background()
	s, _, _ := setup(t)
	action := testAction()
	r := request(t, s, action)
	if same := request(t, s, action); r != same {
		t.Fatalf("repeat request: %+v then %+v", r, same)
	}

	changed := action
	changed.Fingerprint = Fingerprint("record.note", []byte("different fixture"))
	if _, err := s.Request(ctx, relay, changed, r.Summary); !errors.Is(err, ErrConflict) {
		t.Fatalf("different action used same ID: %v", err)
	}
	if _, err := s.Decide(ctx, alice, r.ID, changed.Fingerprint, Approved); !errors.Is(err, ErrConflict) {
		t.Fatalf("different displayed fingerprint: %v", err)
	}
	if _, err := s.Decide(ctx, bob, r.ID, action.Fingerprint, Approved); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other owner confirmed: %v", err)
	}
	if _, err := s.Decide(ctx, relay, r.ID, action.Fingerprint, Approved); !errors.Is(err, ErrForbidden) {
		t.Fatalf("service confirmed without device: %v", err)
	}
	if got, err := s.Claim(ctx, relay, r.ID, action, "key"); err != nil || got.First || got.Approval.State != Pending {
		t.Fatalf("claim before human decision: %+v %v", got, err)
	}
	confirm(t, s, r)
	confirm(t, s, r)
	if _, err := s.Claim(ctx, relay, r.ID, changed, "key"); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed tuple authorized: %v", err)
	}
	otherRun := action
	otherRun.RunID = "run-b"
	if _, err := s.Request(ctx, relay, otherRun, r.Summary); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other owner's run accepted: %v", err)
	}
	if _, err := s.Claim(ctx, alice, r.ID, action, "key"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("human session got executor claim: %v", err)
	}
}

func TestConcurrentClaimsOnlyOneStarts(t *testing.T) {
	ctx := context.Background()
	s, _, path := setup(t)
	other, _ := openAt(t, path)
	a := testAction()
	r := request(t, s, a)
	confirm(t, s, r)

	var first atomic.Int32
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Go(func() {
			service := s
			if i%2 == 1 {
				service = other
			}
			got, err := service.Claim(ctx, relay, r.ID, a, "stable-claim")
			if err != nil || got.Approval.State != Claimed {
				t.Errorf("claim failed: %+v %v", got, err)
			}
			if got.First {
				first.Add(1)
			}
		})
	}
	wg.Wait()
	if first.Load() != 1 {
		t.Fatalf("authorized starts: %d", first.Load())
	}
	if _, err := s.Claim(ctx, relay, r.ID, a, "another-claim"); !errors.Is(err, ErrConflict) {
		t.Fatalf("claim with another key accepted: %v", err)
	}
	if _, err := s.Finish(ctx, relay, r.ID, a, "wrong", Completed); !errors.Is(err, ErrConflict) {
		t.Fatalf("wrong key completed: %v", err)
	}
	for range 2 {
		rec, err := s.Finish(ctx, relay, r.ID, a, "stable-claim", Completed)
		if err != nil || rec.State != Completed {
			t.Fatalf("completion: %+v %v", rec, err)
		}
	}
	got, err := s.Claim(ctx, relay, r.ID, a, "stable-claim")
	if err != nil || got.First || got.Approval.State != Completed {
		t.Fatalf("read completed claim: %+v %v", got, err)
	}
}

func TestDeniedAndExpiredCannotClaim(t *testing.T) {
	ctx := context.Background()
	for _, state := range []State{Denied, Expired, "approved_then_expired"} {
		t.Run(string(state), func(t *testing.T) {
			s, _, _ := setup(t)
			now := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
			s.now = func() time.Time { return now }
			a := testAction()
			r := request(t, s, a)
			want := state
			switch state {
			case Denied:
				if _, err := s.Decide(ctx, alice, r.ID, a.Fingerprint, Denied); err != nil {
					t.Fatal(err)
				}
				if _, err := s.Decide(ctx, alice, r.ID, a.Fingerprint, Approved); !errors.Is(err, ErrConflict) {
					t.Fatalf("denied reopened: %v", err)
				}
			case Expired:
				now = now.Add(requestWindow)
				rec, err := s.Decide(ctx, alice, r.ID, a.Fingerprint, Approved)
				if err != nil || rec.State != Expired {
					t.Fatalf("confirmed when expired: %+v %v", rec, err)
				}
			default:
				confirm(t, s, r)
				now = now.Add(claimWindow)
				want = Expired
			}
			got, err := s.Claim(ctx, relay, r.ID, a, "key")
			if err != nil || got.First || got.Approval.State != want {
				t.Fatalf("terminal approval: %+v %v", got, err)
			}
			rec, err := s.Get(ctx, alice, r.ID)
			if err != nil || rec.State != want {
				t.Fatalf("terminal state not persisted: %+v %v", rec, err)
			}
		})
	}
}

func TestUncertainDispatchSurvivesRestartWithoutReauthorization(t *testing.T) {
	ctx := context.Background()
	s, db, path := setup(t)
	a := testAction()
	r := request(t, s, a)
	confirm(t, s, r)
	got, err := s.Claim(ctx, relay, r.ID, a, "one")
	if err != nil || !got.First {
		t.Fatalf("first claim: %+v %v", got, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, _ = openAt(t, path)
	got, err = s.Claim(ctx, relay, r.ID, a, "one")
	if err != nil || got.First || got.Approval.State != Claimed {
		t.Fatalf("uncertain claim after restart: %+v %v", got, err)
	}
	rec, err := s.Finish(ctx, relay, r.ID, a, "one", Unknown)
	if err != nil || rec.State != Unknown {
		t.Fatalf("record uncertainty: %+v %v", rec, err)
	}
	if _, err := s.Finish(ctx, relay, r.ID, a, "one", Completed); !errors.Is(err, ErrConflict) {
		t.Fatalf("unknown overwritten: %v", err)
	}
	got, err = s.Claim(ctx, relay, r.ID, a, "one")
	if err != nil || got.First || got.Approval.State != Unknown {
		t.Fatalf("unknown reauthorized: %+v %v", got, err)
	}
}

func TestMissingOrAlteredReviewScopeFailsClosed(t *testing.T) {
	ctx := context.Background()
	s, db, path := setup(t)
	action := testAction()
	legacy, err := s.Request(ctx, relay, action, "legacy")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Decide(ctx, alice, legacy.ID, action.Fingerprint, Approved); !errors.Is(err, ErrConflict) {
		t.Fatalf("legacy approve: %v", err)
	}
	if _, err := s.Decide(ctx, alice, legacy.ID, action.Fingerprint, Denied); err != nil {
		t.Fatalf("legacy deny: %v", err)
	}

	action, err = ReviewedAction("run-a", "action-b", "preview:fixture")
	if err != nil {
		t.Fatal(err)
	}
	wrong, err := ReviewedAction("run-a", "action-b", "preview:other")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.RequestReviewed(ctx, relay, action, "preview:other", "mismatch"); !errors.Is(err, ErrConflict) {
		t.Fatalf("mismatched scope accepted: %v", err)
	}
	r := request(t, s, action)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, _ = openAt(t, path)
	r, err = s.Get(ctx, alice, r.ID)
	if err != nil || r.ReviewScope() == nil || r.ReviewScope().Destination != "preview:fixture" {
		t.Fatalf("scope after reopen: %+v %v", r, err)
	}
	if _, err := s.Decide(ctx, alice, r.ID, wrong.Fingerprint, Approved); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed digest: %v", err)
	}
	confirm(t, s, r)
	if _, err := s.Claim(ctx, relay, r.ID, wrong, "claim"); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed claim scope: %v", err)
	}
}
