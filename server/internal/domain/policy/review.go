package policy

import (
	"context"
	"strings"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

const reviewKind = "preview.record_note.v1"
const reviewNote = "Synthetic approval fixture"

// ReviewScope describes the only reviewed fixture. It cannot name URLs, files,
// credentials, executable commands, or any destination outside the preview namespace.
type ReviewScope struct {
	Operation   string `json:"operation"`
	Destination string `json:"destination"`
	Note        string `json:"note"`
}

func ReviewedAction(runID, actionID, destination string) (Action, error) {
	suffix, ok := strings.CutPrefix(destination, "preview:")
	if !ok || len(suffix) == 0 || len(suffix) > 48 {
		return Action{}, ErrInvalid
	}
	for _, c := range suffix {
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-') {
			return Action{}, ErrInvalid
		}
	}
	a := Action{RunID: runID, ActionID: actionID, Kind: reviewKind,
		Fingerprint: Fingerprint(reviewKind, []byte(destination+"\n"+reviewNote))}
	if !validAction(a) {
		return Action{}, ErrInvalid
	}
	return a, nil
}

func (s *Approvals) RequestReviewed(ctx context.Context, actor protocol.Principal, action Action, destination, summary string) (Approval, error) {
	expected, err := ReviewedAction(action.RunID, action.ActionID, destination)
	if err != nil || action != expected {
		return Approval{}, ErrConflict
	}
	return s.request(ctx, actor, action, summary, destination)
}

// ReviewScope is available only when the persisted scope matches the exact
// digest and kind that the single-action claim will check.
func (a Approval) ReviewScope() *ReviewScope {
	expected, err := ReviewedAction(a.Action.RunID, a.Action.ActionID, a.ReviewDestination)
	if err != nil || a.Action != expected {
		return nil
	}
	return &ReviewScope{Operation: "Record synthetic note (preview)", Destination: a.ReviewDestination, Note: reviewNote}
}
