package sharing

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

// GrantHistory is a deliberately narrow participant projection. A fetch
// authorization does not prove that file opening, streaming, or saving succeeded.
type GrantHistory struct {
	GrantID   string             `json:"grant_id"`
	State     string             `json:"state"`
	ExpiresAt time.Time          `json:"expires_at,omitzero"`
	Items     []GrantHistoryItem `json:"items"`
	HasOlder  bool               `json:"has_older"`
}

type GrantHistoryItem struct {
	Action      string    `json:"action"`
	ActorUserID string    `json:"actor_user_id"`
	At          time.Time `json:"at"`
}

func (r *Requests) GrantHistory(ctx context.Context, caller protocol.Principal, grantID string) (GrantHistory, error) {
	if !r.activeGrantDevice(ctx, caller) {
		return GrantHistory{}, missingGrant()
	}
	tx, err := r.db.Read(ctx).BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return GrantHistory{}, err
	}
	defer tx.Rollback()
	var requestID string
	var deadline, revoked sql.NullInt64
	err = tx.QueryRowContext(ctx, `SELECT request_id,expires_unix,revoked_unix FROM sharing_file_grants
 WHERE id=? AND (owner_user_id=? OR grantee_user_id=?)`, grantID, caller.UserID, caller.UserID).Scan(&requestID, &deadline, &revoked)
	if errors.Is(err, sql.ErrNoRows) {
		return GrantHistory{}, missingGrant()
	}
	if err != nil {
		return GrantHistory{}, err
	}

	result := GrantHistory{GrantID: grantID, State: "active", Items: []GrantHistoryItem{}}
	if deadline.Valid {
		result.ExpiresAt = time.Unix(deadline.Int64, 0).UTC()
		if !time.Now().Before(result.ExpiresAt) {
			result.State = "expired"
		}
	}
	if revoked.Valid {
		result.State = "revoked"
	}
	// The single Sharing writer assigns row ids in committed order. Scope by
	// request and grant; do not return detail_json (it may contain paths).
	rows, err := tx.QueryContext(ctx, `SELECT kind,actor_user_id,ts FROM sharing_access_receipts
 WHERE request_id=? AND kind IN ('grant.issued','grant.fetch_authorized','grant.revoked')
 AND json_extract(payload_json,'$.detail_json.grant_id')=?
 ORDER BY rowid DESC LIMIT 101`, requestID, grantID)
	if err != nil {
		return GrantHistory{}, err
	}
	defer rows.Close()
	for rows.Next() {
		if len(result.Items) == 100 {
			result.HasOlder = true
			break
		}
		var item GrantHistoryItem
		var at string
		if err := rows.Scan(&item.Action, &item.ActorUserID, &at); err != nil {
			return GrantHistory{}, err
		}
		item.At, err = time.Parse(time.RFC3339, at)
		if err != nil {
			return GrantHistory{}, err
		}
		result.Items = append(result.Items, item)
	}
	if err := rows.Err(); err != nil {
		return GrantHistory{}, err
	}
	slices.Reverse(result.Items)
	return result, nil
}
