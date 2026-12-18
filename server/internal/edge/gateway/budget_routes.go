package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/ihsieh31/alca-bots/server/internal/domain/governance"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

type BudgetAdministration interface {
	PendingReservations(context.Context, protocol.Principal, governance.BudgetBucket, string) (governance.PendingBudgetPage, error)
	AdminBalance(context.Context, protocol.Principal, governance.BudgetBucket) (governance.BudgetBalance, error)
	Reconcile(context.Context, protocol.Principal, governance.BudgetBucket, string, governance.BudgetReconciliation) (protocol.Receipt, error)
}

// RegisterBudgetAdministration is invoked only by future M3 assembly. It uses
// the existing authenticated browser, origin and capability middleware.
func RegisterBudgetAdministration(g *Gateway, b BudgetAdministration) error {
	if g == nil || b == nil {
		return errors.New("gateway: budget administration requires dependencies")
	}
	const base = "/api/v1/admin/budgets/{user}/{month}"
	bucket := func(r *http.Request) governance.BudgetBucket {
		return governance.BudgetBucket{UserID: r.PathValue("user"), Month: r.PathValue("month")}
	}
	if err := g.Register(http.MethodGet, base, governance.BudgetAdminCapability, func(w http.ResponseWriter, r *http.Request, p protocol.Principal) {
		bal, err := b.AdminBalance(r.Context(), p, bucket(r))
		if err != nil {
			writeBudgetError(w, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]governance.BudgetAmount{"settled_micros": bal.Settled, "reserved_micros": bal.Reserved})
	}); err != nil {
		return err
	}
	if err := g.Register(http.MethodGet, base+"/reservations", governance.BudgetAdminCapability, func(w http.ResponseWriter, r *http.Request, p protocol.Principal) {
		page, err := b.PendingReservations(r.Context(), p, bucket(r), r.URL.Query().Get("after"))
		if err != nil {
			writeBudgetError(w, err)
			return
		}
		WriteJSON(w, http.StatusOK, page)
	}); err != nil {
		return err
	}
	return g.Register(http.MethodPost, base+"/reservations/{id}/reconcile", governance.BudgetAdminCapability, func(w http.ResponseWriter, r *http.Request, p protocol.Principal) {
		var request struct {
			Actual   *governance.BudgetAmount `json:"actual_micros"`
			Evidence string                   `json:"evidence"`
		}
		d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		d.DisallowUnknownFields()
		var tail any
		if err := d.Decode(&request); err != nil || request.Actual == nil || d.Decode(&tail) != io.EOF {
			writeBudgetError(w, governance.ErrInvalidBudget)
			return
		}
		receipt, err := b.Reconcile(r.Context(), p, bucket(r), r.PathValue("id"), governance.BudgetReconciliation{Actual: *request.Actual, Evidence: request.Evidence})
		if err != nil {
			writeBudgetError(w, err)
			return
		}
		WriteJSON(w, http.StatusOK, receipt)
	})
}

func writeBudgetError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, governance.ErrInvalidBudget):
		WriteError(w, &protocol.Error{Code: "invalid_request"})
	case errors.Is(err, governance.ErrBudgetUnknown), errors.Is(err, governance.ErrPriceUnknown):
		WriteError(w, &protocol.Error{Code: "not_found"})
	case errors.Is(err, governance.ErrBudgetConflict), errors.Is(err, governance.ErrBudgetOverflow):
		writeProtocolError(w, http.StatusConflict, &protocol.Error{Code: "budget_conflict"})
	default:
		WriteError(w, err)
	}
}
