package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/domain/policy"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

// HumanApprovals is intentionally unable to request, claim or execute actions.
type HumanApprovals interface {
	ListPending(context.Context, protocol.Principal) ([]policy.Approval, error)
	Get(context.Context, protocol.Principal, string) (policy.Approval, error)
	Decide(context.Context, protocol.Principal, string, string, policy.State) (policy.Approval, error)
}

// RegisterApprovals presents the authenticated device lifecycle for M5.
// Stage composition must opt in; there is no claim or finish HTTP route.
func RegisterApprovals(g *Gateway, approvals HumanApprovals) error {
	if g == nil || approvals == nil {
		return errors.New("gateway: RegisterApprovals needs a gateway and approval use cases")
	}
	handlers := []struct {
		method  string
		path    string
		handler func(http.ResponseWriter, *http.Request, protocol.Principal)
	}{
		{http.MethodGet, "/api/v1/approvals", func(w http.ResponseWriter, r *http.Request, actor protocol.Principal) {
			pending, err := approvals.ListPending(r.Context(), actor)
			if err != nil {
				writeApprovalError(w, err)
				return
			}
			views := make([]approvalView, 0, len(pending))
			for _, item := range pending {
				views = append(views, viewApproval(item))
			}
			writeItems(w, views)
		}},
		{http.MethodGet, "/api/v1/approvals/{id}", func(w http.ResponseWriter, r *http.Request, actor protocol.Principal) {
			item, err := approvals.Get(r.Context(), actor, r.PathValue("id"))
			if err != nil {
				writeApprovalError(w, err)
				return
			}
			WriteJSON(w, http.StatusOK, viewApproval(item))
		}},
		{http.MethodPost, "/api/v1/approvals/{id}/decide", func(w http.ResponseWriter, r *http.Request, actor protocol.Principal) {
			decideApproval(w, r, actor, approvals)
		}},
	}
	for _, route := range handlers {
		if err := g.Register(route.method, route.path, policy.DecisionCapability,
			func(w http.ResponseWriter, r *http.Request, actor protocol.Principal) {
				if actor.DeviceID == "" || actor.UserID == "" {
					writeApprovalError(w, policy.ErrForbidden)
					return
				}
				route.handler(w, r, actor)
			}); err != nil {
			return err
		}
	}
	return nil
}

type approvalView struct {
	ReviewedScope *policy.ReviewScope `json:"reviewed_scope,omitempty"`
	ID            string              `json:"id"`
	RunID         string              `json:"run_id"`
	Kind          string              `json:"kind"`
	Fingerprint   string              `json:"fingerprint"`
	Summary       string              `json:"summary"`
	State         policy.State        `json:"state"`
	ExpiresAt     time.Time           `json:"expires_at"`
}

func viewApproval(a policy.Approval) approvalView {
	return approvalView{ReviewedScope: a.ReviewScope(), ID: a.ID, RunID: a.Action.RunID, Kind: a.Action.Kind,
		Fingerprint: a.Action.Fingerprint, Summary: a.Summary, State: a.State, ExpiresAt: a.ExpiresAt}
}

func decideApproval(w http.ResponseWriter, r *http.Request, actor protocol.Principal, approvals HumanApprovals) {
	const maxDecisionBody = 2048
	contentType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || contentType != "application/json" {
		writeApprovalError(w, policy.ErrInvalid)
		return
	}

	var input struct {
		Decision    policy.State `json:"decision"`
		Fingerprint string       `json:"fingerprint"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxDecisionBody)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&input); err != nil {
		writeApprovalError(w, policy.ErrInvalid)
		return
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		writeApprovalError(w, policy.ErrInvalid)
		return
	}
	if input.Decision != policy.Approved && input.Decision != policy.Denied {
		writeApprovalError(w, policy.ErrInvalid)
		return
	}
	result, err := approvals.Decide(r.Context(), actor, r.PathValue("id"), input.Fingerprint, input.Decision)
	if err != nil {
		writeApprovalError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, viewApproval(result))
}

func writeApprovalError(w http.ResponseWriter, err error) {
	code := ""
	switch {
	case errors.Is(err, policy.ErrInvalid):
		code = "invalid_request"
	case errors.Is(err, policy.ErrNotFound):
		code = "not_found"
	case errors.Is(err, policy.ErrForbidden):
		code = "forbidden"
	case errors.Is(err, policy.ErrConflict):
		code = "conflict"
	}
	if code != "" {
		err = &protocol.Error{Code: code, MessageKey: "errors." + code}
	}
	WriteError(w, err)
}
