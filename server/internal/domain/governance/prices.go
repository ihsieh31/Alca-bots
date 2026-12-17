package governance

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"io/fs"
	"math/big"
	"strings"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

//go:embed priceschema/schema/*.sql
var priceSchema embed.FS

// PriceMigrations is opt-in with budget preview. Normal boot does
// not create, configure, or consult the catalog.
func PriceMigrations() store.MigrationSet {
	root, err := fs.Sub(priceSchema, "priceschema")
	if err != nil {
		panic(err)
	}
	return store.MigrationSet{Module: "governance", Layer: 2, FS: root}
}

var ErrPriceUnknown = errors.New("model price not configured")

type PriceKey struct{ Provider, Model string }

// Rates are integer microdollars per million tokens of each kind.
type TokenRates struct{ Input, Output, Cached int64 }

// Input excludes Cached; these are disjoint counts.
type TokenCounts struct{ Input, Output, Cached int64 }

type PriceCatalog struct{ db *store.DB }

func NewPriceCatalog(db *store.DB) *PriceCatalog { return &PriceCatalog{db: db} }

func validPriceKey(k PriceKey) bool {
	for _, s := range []string{k.Provider, k.Model} {
		if s == "" || len(s) > 256 || strings.TrimSpace(s) != s || strings.ContainsAny(s, "\x00\r\n\t") {
			return false
		}
	}
	return true
}
func validRates(r TokenRates) bool { return r.Input >= 0 && r.Output >= 0 && r.Cached >= 0 }

func (c *PriceCatalog) Set(ctx context.Context, by protocol.Principal, k PriceKey, r TokenRates) error {
	if err := requireBudgetAdmin(by); err != nil {
		return err
	}
	if !validPriceKey(k) || !validRates(r) {
		return ErrInvalidBudget
	}
	return c.db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO governance_prices(provider,model,input_rate,output_rate,cached_rate)
  VALUES(?,?,?,?,?) ON CONFLICT(provider,model) DO UPDATE SET input_rate=excluded.input_rate,
  output_rate=excluded.output_rate,cached_rate=excluded.cached_rate`, k.Provider, k.Model, r.Input, r.Output, r.Cached)
		return err
	})
}

func (c *PriceCatalog) Get(ctx context.Context, by protocol.Principal, k PriceKey) (TokenRates, error) {
	if err := requireBudgetAdmin(by); err != nil {
		return TokenRates{}, err
	}
	if !validPriceKey(k) {
		return TokenRates{}, ErrInvalidBudget
	}
	var r TokenRates
	err := c.db.Read(ctx).QueryRowContext(ctx, `SELECT input_rate,output_rate,cached_rate FROM governance_prices
 WHERE provider=? AND model=?`, k.Provider, k.Model).Scan(&r.Input, &r.Output, &r.Cached)
	if errors.Is(err, sql.ErrNoRows) {
		return TokenRates{}, ErrPriceUnknown
	}
	return r, err
}

// TokenCost sums the unrounded amounts and rounds up exactly once to the
// next microdollar. Check overflow after division, not on intermediate products.
func TokenCost(r TokenRates, n TokenCounts) (BudgetAmount, error) {
	if !validRates(r) || n.Input < 0 || n.Output < 0 || n.Cached < 0 {
		return 0, ErrInvalidBudget
	}
	var total, prod, rem big.Int
	for _, p := range [][2]int64{{r.Input, n.Input}, {r.Output, n.Output}, {r.Cached, n.Cached}} {
		total.Add(&total, prod.Mul(big.NewInt(p[0]), big.NewInt(p[1])))
	}
	total.QuoRem(&total, big.NewInt(1_000_000), &rem)
	if rem.Sign() > 0 {
		total.Add(&total, big.NewInt(1))
	}
	if !total.IsInt64() {
		return 0, ErrBudgetOverflow
	}
	return BudgetAmount(total.Int64()), nil
}

// PriceEstimate captures one catalog read and the counts used to compute Total.
// It is a quote input only and conveys no reservation or evidence of spend.
type PriceEstimate struct {
	Key    PriceKey
	Rates  TokenRates
	Counts TokenCounts
	Total  BudgetAmount
}

// Estimate uses Get's owner and capability checks and never writes to the ledger.
func (c *PriceCatalog) Estimate(ctx context.Context, by protocol.Principal, k PriceKey, counts TokenCounts) (PriceEstimate, error) {
	rates, err := c.Get(ctx, by, k)
	if err != nil {
		return PriceEstimate{}, err
	}
	total, err := TokenCost(rates, counts)
	if err != nil {
		return PriceEstimate{}, err
	}
	return PriceEstimate{Key: k, Rates: rates, Counts: counts, Total: total}, nil
}
