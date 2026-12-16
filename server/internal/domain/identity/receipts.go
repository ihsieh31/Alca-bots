package identity

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

const insertReceiptSQL = `INSERT INTO identity_receipts(
	id, actor_user_id, target_user_id, payload_json
) VALUES(?, ?, ?, ?)`

func insertReceipt(ctx context.Context, tx *sql.Tx, receipt protocol.Receipt) error {
	payload, err := json.Marshal(receipt)
	if err != nil {
		return fmt.Errorf("序列化 identity 收據: %w", err)
	}
	if _, err := tx.ExecContext(ctx, insertReceiptSQL,
		receipt.ID, receipt.ActorUserID, receipt.TargetUserID, string(payload),
	); err != nil {
		return fmt.Errorf("寫入 identity 收據: %w", err)
	}
	return nil
}

// Receipts 以 ID 當作游標回傳 identity 收據；空陣列代表沒有更多資料。
func (d *Directory) Receipts(ctx context.Context, afterID string, limit int) ([]protocol.Receipt, error) {
	if limit <= 0 {
		return []protocol.Receipt{}, nil
	}
	query := `SELECT payload_json FROM identity_receipts WHERE id > ? ORDER BY id ASC LIMIT ?`
	rows, err := d.db.Read(ctx).QueryContext(ctx, query, afterID, limit)
	if err != nil {
		return nil, fmt.Errorf("查詢 identity 收據: %w", err)
	}
	defer rows.Close()

	items := make([]protocol.Receipt, 0, limit)
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			return nil, fmt.Errorf("讀取 identity 收據: %w", err)
		}
		var receipt protocol.Receipt
		if err := json.Unmarshal(payload, &receipt); err != nil {
			return nil, fmt.Errorf("解析 identity 收據: %w", err)
		}
		items = append(items, receipt)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("讀取 identity 收據: %w", err)
	}
	return items, nil
}

func newReceipt(kind string, actorID string, target protocol.User, detail map[string]string) (protocol.Receipt, error) {
	id, err := protocol.NewID("rcpt")
	if err != nil {
		return protocol.Receipt{}, err
	}
	if actorID == "" {
		actorID = ServicePrincipal("control").UserID
	}
	if detail == nil {
		detail = map[string]string{}
	}
	encoded, err := json.Marshal(detail)
	if err != nil {
		return protocol.Receipt{}, fmt.Errorf("序列化 identity 收據內容: %w", err)
	}
	return protocol.Receipt{
		ID:           id,
		ActorKind:    "user",
		ActorUserID:  actorID,
		TargetUserID: target.ID,
		Action:       kind,
		TargetRef:    target.ID,
		TS:           time.Now().UTC().Truncate(time.Second),
		DetailJSON:   encoded,
	}, nil
}

func decodeReceipt(payload string) (protocol.Receipt, error) {
	var receipt protocol.Receipt
	if err := json.Unmarshal([]byte(payload), &receipt); err != nil {
		return protocol.Receipt{}, fmt.Errorf("解析 identity 收據: %w", err)
	}
	return receipt, nil
}
