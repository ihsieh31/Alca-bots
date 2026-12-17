package sharing

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/domain/files"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

type GrantSpec struct {
	Mode      string    `json:"mode"`
	Paths     []string  `json:"paths"`
	ExpiresAt time.Time `json:"expires_at"`
}

type FileGrant struct {
	ID        string    `json:"id"`
	RequestID string    `json:"request_id"`
	OwnerID   string    `json:"owner_user_id"`
	GranteeID string    `json:"grantee_user_id"`
	Mode      string    `json:"mode"`
	Paths     []string  `json:"paths"`
	ExpiresAt time.Time `json:"expires_at,omitzero"`
	RevokedAt time.Time `json:"revoked_at,omitzero"`
}

// ListGrants returns only grants where the caller is an active participant,
// including expired/revoked entries so the client can display their status.
func (r *Requests) ListGrants(ctx context.Context, caller protocol.Principal) ([]FileGrant, error) {
	if !r.activeGrantDevice(ctx, caller) {
		return nil, missingGrant()
	}
	rows, err := r.db.Read(ctx).QueryContext(ctx, grantColumns+` WHERE owner_user_id=? OR grantee_user_id=? ORDER BY created_unix DESC, id DESC`, caller.UserID, caller.UserID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	grants := []FileGrant{}
	for rows.Next() {
		g, err := readGrant(rows)
		if err != nil {
			return nil, err
		}
		grants = append(grants, g)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return grants, nil
}

const grantColumns = `SELECT id, request_id, owner_user_id, grantee_user_id, mode,
	scope_paths_json, expires_unix, revoked_unix FROM sharing_file_grants`

// GrantFiles is an internal port; the caller supplies Files' logical, owner-scoped opener.
type GrantFiles interface {
	OpenGrantSource(context.Context, protocol.Principal, string, string) (io.ReadCloser, error)
}

func readGrant(row rowScanner) (FileGrant, error) {
	var g FileGrant
	var scope string
	var expires, revoked sql.NullInt64
	err := row.Scan(&g.ID, &g.RequestID, &g.OwnerID, &g.GranteeID, &g.Mode, &scope, &expires, &revoked)
	if err != nil {
		return FileGrant{}, err
	}
	if err := json.Unmarshal([]byte(scope), &g.Paths); err != nil {
		return FileGrant{}, err
	}
	if expires.Valid {
		g.ExpiresAt = time.Unix(expires.Int64, 0).UTC()
	}
	if revoked.Valid {
		g.RevokedAt = time.Unix(revoked.Int64, 0).UTC()
	}
	return g, nil
}

func eligibleGrantPath(p string) bool {
	if p == "" || p != path.Clean(p) || strings.ContainsAny(p, "\\\x00") {
		return false
	}
	// Grants select exact logical files, never directories by prefix.
	for _, prefix := range []string{"library/team/", "library/private/", "workspace/"} {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}
	return false
}

func missingGrant() error { return requestError("not_found", "errors.not_found") }

func (r *Requests) activeGrantMember(ctx context.Context, userID string) bool {
	if userID == "" {
		return false
	}
	user, err := r.users.GetUser(ctx, userID)
	return err == nil && user.ID == userID && user.State == "active"
}

func (r *Requests) activeGrantDevice(ctx context.Context, p protocol.Principal) bool {
	return p.DeviceID != "" && r.activeGrantMember(ctx, p.UserID)
}

// IssueGrant records an explicit owner's decision after the initial one-time approval;
// M1 approval by itself never enables another read. This method is not wired to HTTP.
func (r *Requests) IssueGrant(ctx context.Context, owner protocol.Principal, requestID string, spec GrantSpec) (FileGrant, error) {
	if !r.activeGrantDevice(ctx, owner) {
		return FileGrant{}, missingGrant()
	}
	paths := slices.Clone(spec.Paths)
	slices.Sort(paths)
	paths = slices.Compact(paths)
	if len(paths) == 0 || len(paths) > 100 {
		return FileGrant{}, requestError("invalid_request", "errors.invalid_request")
	}
	for _, p := range paths {
		if !eligibleGrantPath(p) {
			return FileGrant{}, requestError("invalid_request", "errors.invalid_request")
		}
	}
	now := time.Now().UTC().Truncate(time.Second)
	expiry := spec.ExpiresAt.UTC().Truncate(time.Second)
	var exp any
	switch spec.Mode {
	case "until":
		if !expiry.After(now) {
			return FileGrant{}, requestError("invalid_request", "errors.invalid_request")
		}
		exp = expiry.Unix()
	case "standing":
		if !spec.ExpiresAt.IsZero() {
			return FileGrant{}, requestError("invalid_request", "errors.invalid_request")
		}
		expiry = time.Time{}
	default:
		return FileGrant{}, requestError("invalid_request", "errors.invalid_request")
	}
	// Read the selected request through its participant projection before opening
	// the writer transaction so the active user lookup cannot nest DB writes.
	req, err := r.GetRequest(ctx, owner, requestID)
	if err != nil || req.OwnerUserID != owner.UserID || !r.activeGrantMember(ctx, req.RequesterUserID) {
		return FileGrant{}, missingGrant()
	}
	var out FileGrant
	err = r.db.Write(ctx, func(tx *sql.Tx) error {
		row, err := scanDecisionRow(tx.QueryRowContext(ctx, decisionSelect+` WHERE id=? AND owner_user_id=?`, requestID, owner.UserID))
		if errors.Is(err, sql.ErrNoRows) {
			return missingGrant()
		}
		if err != nil {
			return err
		}
		if row.state != "approved" {
			return requestError("conflict", "errors.request_conflict")
		}
		// Bind the grant to exact paths from the original request, never a wider prefix.
		var requested []string
		if err := json.Unmarshal([]byte(row.pathsJSON), &requested); err != nil {
			return err
		}
		for _, p := range paths {
			if !slices.Contains(requested, p) {
				return requestError("invalid_request", "errors.invalid_request")
			}
		}

		existing, err := readGrant(tx.QueryRowContext(ctx, grantColumns+` WHERE request_id=?`, requestID))
		if err == nil {
			if existing.Mode != spec.Mode || !existing.ExpiresAt.Equal(expiry) || !slices.Equal(existing.Paths, paths) {
				return requestError("conflict", "errors.request_conflict")
			}
			out = existing // Retries cannot resurrect revoked or expired grants.
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		id, err := protocol.NewID("grt")
		if err != nil {
			return err
		}
		scope, err := json.Marshal(paths)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO sharing_file_grants
            (id,request_id,owner_user_id,grantee_user_id,scope_paths_json,mode,expires_unix,created_unix)
            VALUES(?,?,?,?,?,?,?,?)`, id, requestID, owner.UserID, row.requesterID, string(scope), spec.Mode, exp, now.Unix())
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE sharing_access_requests SET grant_id=? WHERE id=?`, id, requestID); err != nil {
			return err
		}
		out = FileGrant{ID: id, RequestID: requestID, OwnerID: owner.UserID, GranteeID: row.requesterID, Mode: spec.Mode, Paths: paths, ExpiresAt: expiry}
		return grantReceipt(ctx, tx, out, "grant.issued", owner.UserID, row.requesterID, "")
	})
	if err != nil {
		return FileGrant{}, err
	}
	return out, nil
}

// RevokeGrant blocks new fetches. Already delivered bytes cannot be withdrawn.
func (r *Requests) RevokeGrant(ctx context.Context, owner protocol.Principal, grantID string) error {
	if !r.activeGrantDevice(ctx, owner) {
		return missingGrant()
	}
	return r.db.Write(ctx, func(tx *sql.Tx) error {
		g, err := readGrant(tx.QueryRowContext(ctx, grantColumns+` WHERE id=? AND owner_user_id=?`, grantID, owner.UserID))
		if errors.Is(err, sql.ErrNoRows) {
			return missingGrant()
		}
		if err != nil || !g.RevokedAt.IsZero() {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE sharing_file_grants SET revoked_unix=? WHERE id=?`, time.Now().Unix(), grantID); err != nil {
			return err
		}
		return grantReceipt(ctx, tx, g, "grant.revoked", owner.UserID, g.GranteeID, "")
	})
}

// OpenGrantedFile commits the authorization receipt before opening an exact
// owner-scoped path. Revocation and authorization serialize in the Sharing writer;
// an already authorized in-flight read is not retroactively revoked.
func (r *Requests) OpenGrantedFile(ctx context.Context, requester protocol.Principal, grantID, logical string, f GrantFiles) (io.ReadCloser, error) {
	if !eligibleGrantPath(logical) || f == nil || !r.activeGrantDevice(ctx, requester) {
		return nil, missingGrant()
	}
	initial, err := readGrant(r.db.Read(ctx).QueryRowContext(ctx, grantColumns+` WHERE id=? AND grantee_user_id=?`, grantID, requester.UserID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, missingGrant()
	}
	if err != nil {
		return nil, err
	}
	if !r.activeGrantMember(ctx, initial.OwnerID) {
		return nil, missingGrant()
	}
	var accepted FileGrant
	err = r.db.Write(ctx, func(tx *sql.Tx) error {
		g, err := readGrant(tx.QueryRowContext(ctx, grantColumns+` WHERE id=? AND grantee_user_id=?`, grantID, requester.UserID))
		if errors.Is(err, sql.ErrNoRows) {
			return missingGrant()
		}
		if err != nil {
			return err
		}
		if !g.RevokedAt.IsZero() || (!g.ExpiresAt.IsZero() && !time.Now().Before(g.ExpiresAt)) || !slices.Contains(g.Paths, logical) {
			return missingGrant()
		}
		accepted = g
		return grantReceipt(ctx, tx, g, "grant.fetch_authorized", requester.UserID, g.OwnerID, logical)
	})
	if err != nil {
		return nil, err
	}
	reader, err := f.OpenGrantSource(ctx, protocol.Principal{UserID: accepted.OwnerID}, accepted.OwnerID, logical)
	if errors.Is(err, files.ErrNotFound) || errors.Is(err, files.ErrInvalidPath) {
		return nil, missingGrant()
	}
	return reader, err
}

func grantReceipt(ctx context.Context, tx *sql.Tx, g FileGrant, kind, actorID, targetID, logical string) error {
	detail := map[string]string{"request_id": g.RequestID, "grant_id": g.ID}
	if logical != "" {
		detail["logical_path"] = logical
	}
	receipt, err := newReceipt(kind, actorID, targetID, detail)
	if err != nil {
		return err
	}
	return insertReceipt(ctx, tx, receipt)
}
