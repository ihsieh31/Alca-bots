package governance

import (
	"context"
	"errors"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
	"math"
	"path/filepath"
	"testing"
)

func TestBudgetConcurrentReservations(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "budget.db")
	ledger := openBudgetTest(t, path)
	second := openBudgetTest(t, path)
	t.Cleanup(func() { ledger.db.Close(); second.db.Close() })
	key := BudgetBucket{"alice", "2026-12"}
	start := make(chan struct{})
	results := make(chan error, 2)
	for i, instance := range []*BudgetLedger{ledger, second} {
		go func() {
			<-start
			results <- instance.Reserve(ctx, key, []string{"a", "b"}[i], 100, 100)
		}()
	}
	close(start)
	var pass, blocked int
	for i := 0; i < 2; i++ {
		switch err := <-results; {
		case err == nil:
			pass++
		case errors.Is(err, ErrBudgetExceeded):
			blocked++
		default:
			t.Fatal(err)
		}
	}
	if pass != 1 || blocked != 1 || balanceForTest(t, ledger, key) != (BudgetBalance{Reserved: 100}) {
		t.Fatalf("admissions=%d blocked=%d balance=%+v", pass, blocked, balanceForTest(t, ledger, key))
	}
}

func TestBudgetSettlementAndRetry(t *testing.T) {
	ctx := context.Background()
	ledger := openBudgetTest(t, filepath.Join(t.TempDir(), "budget.db"))
	t.Cleanup(func() { ledger.db.Close() })
	key := BudgetBucket{"alice", "2026-12"}
	check := func(got, want error) {
		t.Helper()
		if !errors.Is(got, want) {
			t.Fatalf("got %v want %v", got, want)
		}
	}
	check(ledger.Reserve(ctx, key, "a", 100, 80), nil)
	check(ledger.Reserve(ctx, key, "a", 50, 80), ErrBudgetAlreadyAdmitted)
	check(ledger.Reserve(ctx, key, "a", 100, 70), ErrBudgetConflict)
	check(ledger.Settle(ctx, key, "a", 55), nil)
	check(ledger.Settle(ctx, key, "a", 55), nil)
	check(ledger.Settle(ctx, key, "a", 56), ErrBudgetConflict)
	check(ledger.Release(ctx, key, "a"), ErrBudgetConflict)
	check(ledger.Reserve(ctx, key, "b", 100, 45), nil)
	check(ledger.Release(ctx, key, "b"), nil)
	check(ledger.Release(ctx, key, "b"), nil)
	if b := balanceForTest(t, ledger, key); b != (BudgetBalance{Settled: 55}) {
		t.Fatalf("%+v", b)
	}
}

func TestBudgetOverageAndPeriodIsolation(t *testing.T) {
	ctx := context.Background()
	ledger := openBudgetTest(t, filepath.Join(t.TempDir(), "budget.db"))
	t.Cleanup(func() { ledger.db.Close() })
	prior := BudgetBucket{"alice", "2026-12"}
	next := BudgetBucket{"alice", "2027-01"}
	if err := ledger.Reserve(ctx, prior, "req", 100, 80); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Reserve(ctx, next, "req", 100, 100); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Settle(ctx, prior, "req", 120); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Reserve(ctx, prior, "req2", 100, 1); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatal(err)
	}
	if b := balanceForTest(t, ledger, prior); b != (BudgetBalance{Settled: 120}) {
		t.Fatalf("%+v", b)
	}
	if b := balanceForTest(t, ledger, next); b != (BudgetBalance{Reserved: 100}) {
		t.Fatalf("%+v", b)
	}
}

func TestBudgetOverflowDoesNotMutate(t *testing.T) {
	ctx := context.Background()
	ledger := openBudgetTest(t, filepath.Join(t.TempDir(), "budget.db"))
	t.Cleanup(func() { ledger.db.Close() })
	key := BudgetBucket{"alice", "2026-12"}
	if err := ledger.Reserve(ctx, key, "a", math.MaxInt64, 1); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Reserve(ctx, key, "b", math.MaxInt64, 1); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Settle(ctx, key, "a", math.MaxInt64); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Settle(ctx, key, "b", 1); !errors.Is(err, ErrBudgetOverflow) {
		t.Fatal(err)
	}
	if b := balanceForTest(t, ledger, key); b != (BudgetBalance{Settled: math.MaxInt64, Reserved: 1}) {
		t.Fatalf("%+v", b)
	}
}

func TestBudgetConcurrentDuplicateAdmitsOnce(t *testing.T) {
	ctx := context.Background()
	ledger := openBudgetTest(t, filepath.Join(t.TempDir(), "budget.db"))
	t.Cleanup(func() { ledger.db.Close() })
	key := BudgetBucket{"alice", "2026-12"}
	start := make(chan struct{})
	results := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			<-start
			results <- ledger.Reserve(ctx, key, "same-request", 100, 10)
		}()
	}
	close(start)
	x, y := <-results, <-results
	if !((x == nil && errors.Is(y, ErrBudgetAlreadyAdmitted)) || (y == nil && errors.Is(x, ErrBudgetAlreadyAdmitted))) {
		t.Fatalf("expected one admission and one duplicate, got %v and %v", x, y)
	}
	if got := balanceForTest(t, ledger, key); got != (BudgetBalance{Reserved: 10}) {
		t.Fatalf("%+v", got)
	}
}

func openBudgetTest(t *testing.T, path string) *BudgetLedger {
	t.Helper()
	db, err := store.Open(path, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(context.Background(), []store.MigrationSet{BudgetMigrations()}); err != nil {
		db.Close()
		t.Fatal(err)
	}
	return NewBudgetLedger(db)
}

func balanceForTest(t *testing.T, l *BudgetLedger, k BudgetBucket) BudgetBalance {
	t.Helper()
	b, err := l.Balance(context.Background(), k)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestBudgetSurvivesReopen(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "reopen.db")
	bucket := BudgetBucket{"alice", "2026-12"}
	first := openBudgetTest(t, path)
	if err := first.Reserve(ctx, bucket, "req", 100, 90); err != nil {
		first.db.Close()
		t.Fatal(err)
	}
	if err := first.db.Close(); err != nil {
		t.Fatal(err)
	}
	second := openBudgetTest(t, path)
	if err := second.Reserve(ctx, bucket, "req", 100, 90); !errors.Is(err, ErrBudgetAlreadyAdmitted) {
		second.db.Close()
		t.Fatal(err)
	}
	if err := second.Reserve(ctx, bucket, "req2", 100, 11); !errors.Is(err, ErrBudgetExceeded) {
		second.db.Close()
		t.Fatal(err)
	}
	if err := second.Settle(ctx, bucket, "req", 60); err != nil {
		second.db.Close()
		t.Fatal(err)
	}
	if err := second.db.Close(); err != nil {
		t.Fatal(err)
	}
	third := openBudgetTest(t, path)
	defer third.db.Close()
	if err := third.Settle(ctx, bucket, "req", 60); err != nil {
		t.Fatal(err)
	}
	if b := balanceForTest(t, third, bucket); b != (BudgetBalance{Settled: 60}) {
		t.Fatalf("%+v", b)
	}
}
