package audit

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

const zeroHash = "0000000000000000000000000000000000000000000000000000000000000000"

type canonicalRow struct {
	ID           int64           `json:"id"`
	ReceiptID    string          `json:"receipt_id"`
	TS           string          `json:"ts"`
	ActorKind    string          `json:"actor_kind"`
	ActorUserID  string          `json:"actor_user_id"`
	ActorBotID   string          `json:"actor_bot_id"`
	Action       string          `json:"action"`
	TargetUserID string          `json:"target_user_id"`
	TargetRef    string          `json:"target_ref"`
	DetailJSON   json.RawMessage `json:"detail_json"`
	PrevHash     string          `json:"prev_hash"`
}

func normalizeDetail(detail json.RawMessage) json.RawMessage {
	if len(detail) == 0 {
		return json.RawMessage("null")
	}
	var value any
	if err := json.Unmarshal(detail, &value); err != nil {
		return json.RawMessage("null")
	}
	normalized, err := json.Marshal(value)
	if err != nil {
		return json.RawMessage("null")
	}
	return normalized
}

func rowHash(row canonicalRow) string {
	payload, err := json.Marshal(row)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

func normalizeTS(value time.Time) time.Time {
	return value.UTC().Truncate(time.Second)
}

func scanReceipt(scanner interface{ Scan(...any) error }) (protocol.Receipt, error) {
	var receipt protocol.Receipt
	var ts string
	var detail string
	if err := scanner.Scan(
		&receipt.ID, &ts, &receipt.ActorKind, &receipt.ActorUserID,
		&receipt.ActorBotID, &receipt.Action, &receipt.TargetUserID,
		&receipt.TargetRef, &detail,
	); err != nil {
		return protocol.Receipt{}, err
	}
	parsed, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		return protocol.Receipt{}, fmt.Errorf("解析稽核時間: %w", err)
	}
	receipt.TS = parsed
	receipt.DetailJSON = json.RawMessage(detail)
	return receipt, nil
}

const receiptColumns = `receipt_id, ts, actor_kind, actor_user_id, actor_bot_id, action, target_user_id, target_ref, detail_json`

func (l *Log) notify(ctx context.Context, id int64, receipt protocol.Receipt) error {
	if l.pub == nil {
		return nil
	}
	if err := l.pub.Appended(ctx, id, receipt); err != nil {
		return fmt.Errorf("audit: 發佈事件: %w", err)
	}
	return nil
}

// Append 以收據 ID 冪等寫入稽核紀錄，提交後才通知訂閱者。
func (l *Log) Append(ctx context.Context, receipt protocol.Receipt) error {
	if strings.TrimSpace(receipt.ID) == "" {
		return errors.New("audit: 收據 ID 不可為空")
	}
	ts := normalizeTS(receipt.TS).Format(time.RFC3339)
	detail := normalizeDetail(receipt.DetailJSON)

	var id int64
	err := l.db.Write(ctx, func(tx *sql.Tx) error {
		var existing int64
		err := tx.QueryRowContext(ctx, `SELECT id FROM audit_log WHERE receipt_id = ?`, receipt.ID).Scan(&existing)
		switch {
		case err == nil:
			id = existing
			return nil
		case !errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("audit: 查詢收據: %w", err)
		}

		var prevHash string
		err = tx.QueryRowContext(ctx, `SELECT hash FROM audit_log ORDER BY id DESC LIMIT 1`).Scan(&prevHash)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("audit: 查詢前一筆雜湊: %w", err)
		}
		if errors.Is(err, sql.ErrNoRows) {
			prevHash = zeroHash
		}

		result, err := tx.ExecContext(ctx, `
			INSERT INTO audit_log(`+receiptColumns+`, prev_hash, hash)
			VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			receipt.ID, ts, receipt.ActorKind, receipt.ActorUserID,
			receipt.ActorBotID, receipt.Action, receipt.TargetUserID,
			receipt.TargetRef, string(detail), prevHash, "",
		)
		if err != nil {
			return fmt.Errorf("audit: 寫入收據: %w", err)
		}
		id, err = result.LastInsertId()
		if err != nil {
			return fmt.Errorf("audit: 讀取紀錄 ID: %w", err)
		}

		row := canonicalRow{
			ID: id, ReceiptID: receipt.ID, TS: ts,
			ActorKind: receipt.ActorKind, ActorUserID: receipt.ActorUserID,
			ActorBotID: receipt.ActorBotID, Action: receipt.Action,
			TargetUserID: receipt.TargetUserID, TargetRef: receipt.TargetRef,
			DetailJSON: detail, PrevHash: prevHash,
		}
		hash := rowHash(row)
		if hash == "" {
			return errors.New("audit: 計算雜湊失敗")
		}
		if _, err := tx.ExecContext(ctx, `UPDATE audit_log SET hash = ? WHERE id = ?`, hash, id); err != nil {
			return fmt.Errorf("audit: 寫入雜湊: %w", err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return l.notify(ctx, id, receipt)
}

// ListByTarget 以 id 游標分頁查詢指定 target_user_id 的稽核紀錄。
func (l *Log) ListByTarget(ctx context.Context, userID string, after int64, limit int) ([]protocol.Receipt, int64, error) {
	if limit <= 0 {
		return nil, after, nil
	}
	query := `SELECT ` + receiptColumns + ` FROM audit_log
		WHERE target_user_id = ? AND id > ? ORDER BY id ASC LIMIT ?`
	rows, err := l.db.Read(ctx).QueryContext(ctx, query, userID, after, limit)
	if err != nil {
		return nil, after, fmt.Errorf("audit: 查詢紀錄: %w", err)
	}
	defer rows.Close()

	items := []protocol.Receipt{}
	next := after
	for rows.Next() {
		receipt, err := scanReceipt(rows)
		if err != nil {
			return nil, after, fmt.Errorf("audit: 讀取紀錄: %w", err)
		}
		items = append(items, receipt)
	}
	if err := rows.Err(); err != nil {
		return nil, after, fmt.Errorf("audit: 讀取紀錄: %w", err)
	}
	if len(items) == 0 {
		return items, after, nil
	}
	if err := l.db.Read(ctx).QueryRowContext(ctx,
		`SELECT id FROM audit_log WHERE target_user_id = ? AND receipt_id = ?`,
		userID, items[len(items)-1].ID,
	).Scan(&next); err != nil {
		return nil, after, fmt.Errorf("audit: 查詢游標: %w", err)
	}
	return items, next, nil
}

// Verify 從頭重算整條雜湊鏈，回傳是否完整與已驗證的筆數。
func (l *Log) Verify(ctx context.Context) (bool, int64, error) {
	rows, err := l.db.Read(ctx).QueryContext(ctx,
		`SELECT id, `+receiptColumns+`, prev_hash, hash FROM audit_log ORDER BY id ASC`,
	)
	if err != nil {
		return false, 0, fmt.Errorf("audit: 查詢驗證資料: %w", err)
	}
	defer rows.Close()

	prev := zeroHash
	var count int64
	for rows.Next() {
		var id int64
		var receiptID, ts, actorKind, actorUserID, actorBotID, action string
		var targetUserID, targetRef, detail, storedPrev, storedHash string
		if err := rows.Scan(
			&id, &receiptID, &ts, &actorKind, &actorUserID, &actorBotID,
			&action, &targetUserID, &targetRef, &detail, &storedPrev, &storedHash,
		); err != nil {
			return false, count, fmt.Errorf("audit: 讀取驗證資料: %w", err)
		}
		count++
		if storedPrev != prev {
			return false, count, nil
		}
		row := canonicalRow{
			ID: id, ReceiptID: receiptID, TS: ts,
			ActorKind: actorKind, ActorUserID: actorUserID, ActorBotID: actorBotID,
			Action: action, TargetUserID: targetUserID, TargetRef: targetRef,
			DetailJSON: normalizeDetail(json.RawMessage(detail)), PrevHash: storedPrev,
		}
		if rowHash(row) != storedHash {
			return false, count, nil
		}
		prev = storedHash
	}
	if err := rows.Err(); err != nil {
		return false, count, fmt.Errorf("audit: 讀取驗證資料: %w", err)
	}
	return true, count, nil
}
