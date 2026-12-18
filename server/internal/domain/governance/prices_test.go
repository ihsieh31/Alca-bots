package governance

import (
	"context"
	"errors"
	"math"
	"path/filepath"
	"testing"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

func TestPriceCatalogDurabilityAndGate(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "catalog.db")
	owner := protocol.Principal{UserID: "owner", Role: "owner", Capabilities: []string{BudgetAdminCapability}}
	admin := protocol.Principal{UserID: "admin", Role: "admin", Capabilities: []string{BudgetAdminCapability}}
	key := PriceKey{"fixture", "model"}
	open := func() *store.DB {
		t.Helper()
		db, err := store.Open(path, store.Options{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		return db
	}
	db := open()
	if err := db.Migrate(ctx, []store.MigrationSet{Migrations(), BudgetMigrations()}); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.Read(ctx).QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE name='governance_prices'").Scan(&count); err != nil || count != 0 {
		t.Fatalf("unexpected preview table: %d %v", count, err)
	}
	if err := db.Migrate(ctx, []store.MigrationSet{PriceMigrations()}); err != nil {
		t.Fatal(err)
	}
	catalog := NewPriceCatalog(db)
	if _, err := catalog.Get(ctx, owner, key); !errors.Is(err, ErrPriceUnknown) {
		t.Fatal(err)
	}
	if err := catalog.Set(ctx, admin, key, TokenRates{1, 2, 3}); err == nil {
		t.Fatal("non-owner may write")
	}
	if _, err := catalog.Get(ctx, admin, key); err == nil {
		t.Fatal("non-owner may read")
	}
	if err := catalog.Set(ctx, owner, key, TokenRates{-1, 2, 3}); !errors.Is(err, ErrInvalidBudget) {
		t.Fatal(err)
	}
	for _, r := range []TokenRates{{1, 2, 3}, {7, 9, 3}} {
		if err := catalog.Set(ctx, owner, key, r); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = open()
	if err := db.Migrate(ctx, []store.MigrationSet{Migrations(), BudgetMigrations(), PriceMigrations()}); err != nil {
		t.Fatal(err)
	}
	if got, err := NewPriceCatalog(db).Get(ctx, owner, key); err != nil || got != (TokenRates{7, 9, 3}) {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestTokenCostRoundingAndBounds(t *testing.T) {
	for _, tc := range []struct {
		rate  TokenRates
		count TokenCounts
		want  BudgetAmount
		err   error
	}{
		{TokenRates{1, 2, 3}, TokenCounts{1, 1, 1}, 1, nil},
		{TokenRates{1_000_000, 2_000_000, 3_000_000}, TokenCounts{1, 2, 3}, 14, nil},
		{TokenRates{1_000_000, 0, 0}, TokenCounts{math.MaxInt64, 0, 0}, math.MaxInt64, nil},
		{TokenRates{math.MaxInt64, 0, 0}, TokenCounts{math.MaxInt64, 0, 0}, 0, ErrBudgetOverflow},
		{TokenRates{1, 2, 3}, TokenCounts{1, 2, -3}, 0, ErrInvalidBudget},
	} {
		got, err := TokenCost(tc.rate, tc.count)
		if got != tc.want || !errors.Is(err, tc.err) {
			t.Fatalf("%+v: got %d,%v", tc, got, err)
		}
	}
}

func TestPriceEstimateSnapshotAndGate(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "estimate.db"), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Migrate(ctx, []store.MigrationSet{Migrations(), BudgetMigrations(), PriceMigrations()}); err != nil {
		t.Fatal(err)
	}
	c := NewPriceCatalog(db)
	owner := protocol.Principal{UserID: "owner", Role: "owner", Capabilities: []string{BudgetAdminCapability}}
	key := PriceKey{"fixture", "model"}
	counts := TokenCounts{1, 2, 3}
	if got, err := c.Estimate(ctx, owner, key, counts); !errors.Is(err, ErrPriceUnknown) || got != (PriceEstimate{}) {
		t.Fatalf("missing: %+v %v", got, err)
	}
	first := TokenRates{999999, 2, 3}
	if err := c.Set(ctx, owner, key, first); err != nil {
		t.Fatal(err)
	}
	for _, by := range []protocol.Principal{
		{UserID: "owner", Role: "owner"},
		{UserID: "admin", Role: "admin", Capabilities: owner.Capabilities},
	} {
		got, err := c.Estimate(ctx, by, key, counts)
		var denied *protocol.Error
		if !errors.As(err, &denied) || denied.Code != "forbidden" || got != (PriceEstimate{}) {
			t.Fatalf("gate: %+v %v", got, err)
		}
	}
	if got, err := c.Estimate(ctx, owner, key, TokenCounts{Input: -1}); !errors.Is(err, ErrInvalidBudget) || got != (PriceEstimate{}) {
		t.Fatalf("invalid: %+v %v", got, err)
	}
	old, err := c.Estimate(ctx, owner, key, counts)
	if err != nil {
		t.Fatal(err)
	}
	second := TokenRates{1000000, 2000000, 3000000}
	if err := c.Set(ctx, owner, key, second); err != nil {
		t.Fatal(err)
	}
	current, err := c.Estimate(ctx, owner, key, counts)
	if err != nil || current != (PriceEstimate{key, second, counts, 14}) {
		t.Fatalf("current: %+v %v", current, err)
	}
	// 1,000,012 millionths of a microdollar rounds up once to 2.
	if old != (PriceEstimate{key, first, counts, 2}) {
		t.Fatalf("old: %+v", old)
	}
}
