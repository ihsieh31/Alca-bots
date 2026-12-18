package gateway

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"unicode/utf8"

	"github.com/ihsieh31/alca-bots/server/internal/domain/governance"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

const forecastScope = "local_forecast_only"

// RegisterDraftRates exposes one provider/model pair at a time. PUT replaces
// all three rates. Decimal strings preserve int64 precision in browser clients.
// These are local forecasts only, independent of provider prices and charges.
func RegisterDraftRates(g *Gateway, catalog *governance.PriceCatalog) error {
	if g == nil || catalog == nil {
		return errors.New("gateway: draft rates require dependencies")
	}
	const path = "/api/v1/admin/draft-rates"
	handle := func(w http.ResponseWriter, r *http.Request, p protocol.Principal) {
		w.Header().Set("Cache-Control", "no-store")
		invalid := func() { writeBudgetError(w, governance.ErrInvalidBudget) }
		if len(r.URL.RawQuery) > 2048 {
			invalid()
			return
		}
		q, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil || len(q) != 2 || len(q["provider"]) != 1 || len(q["model"]) != 1 {
			invalid()
			return
		}
		key := governance.PriceKey{Provider: q.Get("provider"), Model: q.Get("model")}
		if !utf8.ValidString(key.Provider) || !utf8.ValidString(key.Model) {
			invalid()
			return
		}
		var rates governance.TokenRates
		if r.Method == http.MethodPut {
			var ok bool
			rates, ok = decodeDraftRates(http.MaxBytesReader(w, r.Body, 1024))
			if !ok {
				invalid()
				return
			}
			err = catalog.Set(r.Context(), p, key, rates)
		} else {
			rates, err = catalog.Get(r.Context(), p, key)
		}
		if errors.Is(err, governance.ErrPriceUnknown) && r.Method == http.MethodGet {
			writeProtocolError(w, http.StatusNotFound, &protocol.Error{Code: "draft_rate_not_configured"})
			return
		}
		if err != nil {
			writeBudgetError(w, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]string{
			"provider": key.Provider, "model": key.Model, "scope": forecastScope,
			"input": strconv.FormatInt(rates.Input, 10), "output": strconv.FormatInt(rates.Output, 10), "cached": strconv.FormatInt(rates.Cached, 10),
			"unit": "microdollars_per_million_tokens",
		})
	}
	if err := g.Register(http.MethodGet, path, governance.BudgetAdminCapability, handle); err != nil {
		return err
	}
	return g.Register(http.MethodPut, path, governance.BudgetAdminCapability, handle)
}

// Reject duplicate fields, implicit zeros and noncanonical decimal values.
func decodeDraftRates(body io.Reader) (governance.TokenRates, bool) {
	d := json.NewDecoder(body)
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return governance.TokenRates{}, false
	}
	var rates governance.TokenRates
	fields := map[string]*int64{"input": &rates.Input, "output": &rates.Output, "cached": &rates.Cached, "acknowledge": nil}
	for d.More() {
		k, err := d.Token()
		name, _ := k.(string)
		dst, ok := fields[name]
		var value string
		if err != nil || !ok || d.Decode(&value) != nil {
			return governance.TokenRates{}, false
		}
		delete(fields, name)
		if dst == nil {
			if value != forecastScope {
				return governance.TokenRates{}, false
			}
			continue
		}
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil || n < 0 || strconv.FormatInt(n, 10) != value {
			return governance.TokenRates{}, false
		}
		*dst = n
	}
	if tok, err := d.Token(); err != nil || tok != json.Delim('}') || len(fields) != 0 {
		return governance.TokenRates{}, false
	}
	_, err := d.Token()
	return rates, err == io.EOF
}
