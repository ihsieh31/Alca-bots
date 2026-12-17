// Package policy records human decisions for individually identified actions.
// It does not run actions or transport credentials.
package policy

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

//go:embed schema
var schema embed.FS

const (
	DecisionCapability = "approval.decide"
	// RequestCapability and ClaimCapability are server-side capabilities.
	// ClaimCapability must not be provided to browsers or model runs.
	RequestCapability = "approval.request"
	ClaimCapability   = "approval.claim"

	requestWindow = 30 * time.Minute
	claimWindow   = 24 * time.Hour
)

var (
	ErrInvalid   = errors.New("policy: invalid approval input")
	ErrForbidden = errors.New("policy: approval capability required")
	ErrNotFound  = errors.New("policy: approval or authorized run not found")
	ErrConflict  = errors.New("policy: conflicting approval action or transition")
)

type State string

const (
	Pending   State = "pending"
	Approved  State = "approved"
	Denied    State = "denied"
	Expired   State = "expired"
	Claimed   State = "claimed"
	Completed State = "completed"
	Unknown   State = "unknown"
)

// Runs is injected by composition and checks the authenticated owner of a run.
type Runs interface {
	OwnsRun(context.Context, protocol.Principal, string) error
}

// Action binds an approval to one exact owner/run/action/digest tuple. ActionID
// must be allocated by the trusted calling service and stable across retries.
type Action struct {
	RunID       string
	ActionID    string
	Kind        string
	Fingerprint string
}

type Approval struct {
	ReviewDestination string `json:"-"`
	ID                string
	UserID            string
	Action            Action
	Summary           string
	State             State
	CreatedAt         time.Time
	ExpiresAt         time.Time
}

type ClaimResult struct {
	Approval Approval
	// First is true only after a new claim's transaction commits. The same
	// key can read the result again but never gets another permission to start.
	First bool
}

type Approvals struct {
	db   *store.DB
	runs Runs
	now  func() time.Time
}

func NewApprovals(db *store.DB, runs Runs) *Approvals {
	return &Approvals{db: db, runs: runs, now: time.Now}
}

func Migrations() store.MigrationSet {
	return store.MigrationSet{Module: "policy", Layer: 3, FS: schema}
}

// Fingerprint binds kind and the exact bytes of a trusted normalized action.
// The caller must use the same serialization that will be used for dispatch.
func Fingerprint(kind string, normalized []byte) string {
	b, _ := json.Marshal([2]string{kind, hex.EncodeToString(normalized)})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Request is idempotent for the same owner, run, action, digest, and safe summary.
func (s *Approvals) Request(ctx context.Context, actor protocol.Principal, action Action, summary string) (Approval, error) {
	return s.request(ctx, actor, action, summary, "")
}

func (s *Approvals) request(ctx context.Context, actor protocol.Principal, action Action, summary, destination string) (Approval, error) {
	if err := s.authorizeRun(ctx, actor, RequestCapability, action.RunID); err != nil {
		return Approval{}, err
	}
	if !validAction(action) || !validText(summary, 1024) {
		return Approval{}, ErrInvalid
	}
	var output Approval
	err := s.db.Write(ctx, func(tx *sql.Tx) error {
		now := s.now().UTC().Truncate(time.Millisecond)
		row, err := scan(tx.QueryRowContext(ctx, approvalSelect+
			" WHERE user_id = ? AND run_id = ? AND action_id = ?", actor.UserID, action.RunID, action.ActionID))
		if err == nil {
			if row.Action != action || row.Summary != summary || row.ReviewDestination != destination {
				return ErrConflict
			}
			if row.expire(now) {
				if err := save(ctx, tx, row, now); err != nil {
					return err
				}
			}
			output = row.Approval
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		id, err := protocol.NewID("apr")
		if err != nil {
			return err
		}
		expires := now.Add(requestWindow)
		_, err = tx.ExecContext(ctx, `INSERT INTO policy_approvals
			(id,user_id,run_id,action_id,kind,fingerprint,summary,state,created_at_ms,expires_at_ms,review_destination)
			VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
			id, actor.UserID, action.RunID, action.ActionID, action.Kind, action.Fingerprint,
			summary, Pending, now.UnixMilli(), expires.UnixMilli(), destination)
		if err != nil {
			return err
		}
		output = Approval{ReviewDestination: destination, ID: id, UserID: actor.UserID, Action: action, Summary: summary, State: Pending, CreatedAt: now, ExpiresAt: expires}
		return receipt(ctx, tx, output, now)
	})
	if err != nil {
		return Approval{}, err
	}
	return output, nil
}

// Get is owner-scoped; it persists expiration if no claim has yet started.
func (s *Approvals) Get(ctx context.Context, actor protocol.Principal, id string) (Approval, error) {
	return s.change(ctx, actor.UserID, id, func(*record, time.Time) error { return nil })
}

// ListPending returns only the owner's still-actionable requests, oldest
// deadline first. As elsewhere, the decision itself rechecks expiration.
func (s *Approvals) ListPending(ctx context.Context, actor protocol.Principal) ([]Approval, error) {
	if !actor.Can(DecisionCapability) || actor.UserID == "" || actor.DeviceID == "" {
		return nil, ErrForbidden
	}
	rows, err := s.db.Read(ctx).QueryContext(ctx, approvalSelect+
		" WHERE user_id=? AND state='pending' AND expires_at_ms>? ORDER BY expires_at_ms,id LIMIT 100",
		actor.UserID, s.now().UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []Approval{}
	for rows.Next() {
		r, err := scan(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, r.Approval)
	}
	return result, rows.Err()
}

// Decide requires an authenticated device with explicit human approval power.
// The decision echoes the fingerprint that the user was shown.
func (s *Approvals) Decide(ctx context.Context, actor protocol.Principal, id, fingerprint string, decision State) (Approval, error) {
	if !actor.Can(DecisionCapability) || actor.DeviceID == "" {
		return Approval{}, ErrForbidden
	}
	if !validFingerprint(fingerprint) || (decision != Approved && decision != Denied) {
		return Approval{}, ErrInvalid
	}
	return s.change(ctx, actor.UserID, id, func(r *record, now time.Time) error {
		if r.Action.Fingerprint != fingerprint || (decision == Approved && r.ReviewScope() == nil) {
			return ErrConflict
		}
		if r.State == decision && r.device == actor.DeviceID {
			return nil
		}
		if r.State == Expired {
			return nil
		}
		if r.State != Pending {
			return ErrConflict
		}
		r.State = decision
		r.device = actor.DeviceID
		if decision == Approved {
			r.ExpiresAt = now.Add(claimWindow)
		}
		return nil
	})
}

// Claim serializes dispatch; only ClaimResult.First authorizes the caller to
// begin the exact action. Any ambiguous claim/dispatch is non-retryable.
func (s *Approvals) Claim(ctx context.Context, actor protocol.Principal, id string, action Action, key string) (ClaimResult, error) {
	if err := s.authorizeRun(ctx, actor, ClaimCapability, action.RunID); err != nil {
		return ClaimResult{}, err
	}
	if !validAction(action) || !validText(key, 256) {
		return ClaimResult{}, ErrInvalid
	}
	first := false
	out, err := s.change(ctx, actor.UserID, id, func(r *record, _ time.Time) error {
		if r.Action != action {
			return ErrConflict
		}
		switch r.State {
		case Approved:
			if r.ReviewScope() == nil {
				return ErrConflict
			}
			r.State = Claimed
			r.claimKey = key
			first = true
		case Claimed, Completed, Unknown:
			if r.claimKey != key {
				return ErrConflict
			}
		}
		return nil
	})
	if err != nil {
		return ClaimResult{}, err
	}
	return ClaimResult{Approval: out, First: first}, nil
}

// Finish records a trusted completion or an unknown outcome after dispatch.
// Repeating the same terminal outcome is idempotent and does not reauthorize.
func (s *Approvals) Finish(ctx context.Context, actor protocol.Principal, id string, action Action, key string, outcome State) (Approval, error) {
	if !actor.Can(ClaimCapability) {
		return Approval{}, ErrForbidden
	}
	if !validAction(action) || !validText(key, 256) || (outcome != Completed && outcome != Unknown) {
		return Approval{}, ErrInvalid
	}
	// The owner, action and claim key are already persisted; the run may have
	// become terminal or gone away, so recording the outcome does not reauthorize it.
	return s.change(ctx, actor.UserID, id, func(r *record, _ time.Time) error {
		if r.Action != action || r.claimKey != key {
			return ErrConflict
		}
		if r.State == outcome {
			return nil
		}
		if r.State != Claimed {
			return ErrConflict
		}
		r.State = outcome
		return nil
	})
}

func (s *Approvals) authorizeRun(ctx context.Context, p protocol.Principal, capability, runID string) error {
	if p.UserID == "" || !p.Can(capability) {
		return ErrForbidden
	}
	if !validText(runID, 256) {
		return ErrInvalid
	}
	if s.runs == nil || s.runs.OwnsRun(ctx, p, runID) != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
		return ErrNotFound
	}
	return nil
}

type record struct {
	Approval
	device   string
	claimKey string
}

func (r *record) expire(now time.Time) bool {
	if (r.State == Pending || r.State == Approved) && !now.Before(r.ExpiresAt) {
		r.State = Expired
		return true
	}
	return false
}

const approvalSelect = `SELECT id,user_id,run_id,action_id,kind,fingerprint,summary,state,
	created_at_ms,expires_at_ms,decided_by_device,claim_key,review_destination FROM policy_approvals`

func scan(row interface{ Scan(...any) error }) (record, error) {
	var r record
	var created, expires int64
	err := row.Scan(&r.ID, &r.UserID, &r.Action.RunID, &r.Action.ActionID, &r.Action.Kind,
		&r.Action.Fingerprint, &r.Summary, &r.State, &created, &expires, &r.device, &r.claimKey, &r.ReviewDestination)
	r.CreatedAt, r.ExpiresAt = time.UnixMilli(created).UTC(), time.UnixMilli(expires).UTC()
	return r, err
}

func save(ctx context.Context, tx *sql.Tx, r record, now time.Time) error {
	_, err := tx.ExecContext(ctx, `UPDATE policy_approvals SET state=?,expires_at_ms=?,
		decided_by_device=?,claim_key=? WHERE id=? AND user_id=?`,
		r.State, r.ExpiresAt.UnixMilli(), r.device, r.claimKey, r.ID, r.UserID)
	if err != nil {
		return err
	}
	return receipt(ctx, tx, r.Approval, now)
}

func (s *Approvals) change(ctx context.Context, owner, id string, fn func(*record, time.Time) error) (Approval, error) {
	if owner == "" || !validText(id, 256) {
		return Approval{}, ErrNotFound
	}
	var output Approval
	err := s.db.Write(ctx, func(tx *sql.Tx) error {
		r, err := scan(tx.QueryRowContext(ctx, approvalSelect+" WHERE id=? AND user_id=?", id, owner))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		before := r
		now := s.now().UTC().Truncate(time.Millisecond)
		r.expire(now)
		if err := fn(&r, now); err != nil {
			return err
		}
		if r != before {
			if err := save(ctx, tx, r, now); err != nil {
				return err
			}
		}
		output = r.Approval
		return nil
	})
	if err != nil {
		return Approval{}, err
	}
	return output, nil
}

func validText(value string, max int) bool {
	return len(value) <= max && strings.TrimSpace(value) != "" && !strings.ContainsRune(value, 0)
}

func validAction(a Action) bool {
	return validText(a.RunID, 256) && validText(a.ActionID, 256) && validText(a.Kind, 128) && validFingerprint(a.Fingerprint)
}

func validFingerprint(value string) bool {
	if len(value) != sha256.Size*2 || strings.ToLower(value) != value {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}
