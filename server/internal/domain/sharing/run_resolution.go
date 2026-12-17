package sharing

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

// RunResolutionState is the status of an exact run-linked request. Approved
// requests whose deliveries are not yet published are still pending here.
type RunResolutionState string

const (
	RunResolutionPending   RunResolutionState = "pending"
	RunResolutionApproved  RunResolutionState = "approved"
	RunResolutionDenied    RunResolutionState = "denied"
	RunResolutionExpired   RunResolutionState = "expired"
	RunResolutionCancelled RunResolutionState = "cancelled"
)

// RunResolution exposes only an outcome and, when approved, an opaque
// reference. It does not authorize a read or a new run attempt.
type RunResolution struct {
	state RunResolutionState
	ref   string
}

func (r RunResolution) State() RunResolutionState { return r.state }

func (r RunResolution) PublishedDeliveryRef() (string, bool) {
	return r.ref, r.state == RunResolutionApproved && r.ref != ""
}

// LookupRunResolution rechecks durable Sharing state for the current requester.
// Missing, unrelated and unlinked requests are deliberately indistinguishable.
func (r *Requests) LookupRunResolution(ctx context.Context, requester protocol.Principal, requestID, sourceRunID string) (RunResolution, error) {
	notFound := func() (RunResolution, error) { return RunResolution{}, requestError("not_found", "errors.not_found") }
	if requester.UserID == "" || requestID == "" || sourceRunID == "" {
		return notFound()
	}
	var state RunResolutionState
	var expiresAt, ref string
	err := r.db.Read(ctx).QueryRowContext(ctx, `
SELECT a.state, a.expires_at, COALESCE(d.id, '')
FROM sharing_access_requests a
LEFT JOIN sharing_deliveries d ON a.state = 'approved'
 AND d.id = a.delivery_id AND d.request_id = a.id
 AND d.from_user_id = a.owner_user_id AND d.to_user_id = a.requester_user_id
 AND d.published_at <> ''
WHERE a.id = ? AND a.requester_user_id = ? AND a.source_run_id = ?`, requestID, requester.UserID, sourceRunID).Scan(&state, &expiresAt, &ref)
	if errors.Is(err, sql.ErrNoRows) {
		return notFound()
	}
	if err != nil {
		return RunResolution{}, err
	}
	switch state {
	case RunResolutionApproved:
		if ref == "" {
			state = RunResolutionPending
		}
	case RunResolutionPending:
		deadline, err := time.Parse(time.RFC3339, expiresAt)
		if err != nil {
			return RunResolution{}, err
		}
		if !time.Now().UTC().Before(deadline) {
			state = RunResolutionExpired
		}
	}
	return RunResolution{state: state, ref: ref}, nil
}
