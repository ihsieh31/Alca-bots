package governance

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

// RecordUsage 以 receipt_id 去重累加用量，並保存不可變收據；恢復重送不會重算。
func (s *Service) RecordUsage(ctx context.Context, record protocol.UsageRecord) error {
	if err := validateUsage(record); err != nil {
		return err
	}
	day := time.Now().UTC().Format("2006-01-02")
	payload, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("序列化用量收據: %w", err)
	}
	receipt := protocol.Receipt{
		ID:           record.ReceiptID,
		ActorKind:    "system",
		TargetUserID: record.UserID,
		Action:       "usage.recorded",
		TargetRef:    record.BotID,
		TS:           time.Now().UTC(),
		DetailJSON:   payload,
	}
	receiptJSON, err := json.Marshal(receipt)
	if err != nil {
		return fmt.Errorf("序列化用量收據資料列: %w", err)
	}

	return s.db.Write(ctx, func(tx *sql.Tx) error {
		var existing string
		err := tx.QueryRowContext(ctx,
			`SELECT receipt_id FROM governance_usage_receipts WHERE receipt_id = ?`, record.ReceiptID,
		).Scan(&existing)
		switch {
		case err == nil:
			return nil
		case !errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("查詢用量收據: %w", err)
		}

		_, err = tx.ExecContext(ctx, `INSERT INTO governance_usage(
			day, user_id, bot_id, credential_source, model, purpose,
			tokens_in, tokens_out, cost_usd, runs, run_seconds
		) VALUES(?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?)
		ON CONFLICT(day, user_id, bot_id, credential_source, model, purpose) DO UPDATE SET
			tokens_in = tokens_in + excluded.tokens_in,
			tokens_out = tokens_out + excluded.tokens_out,
			runs = runs + excluded.runs,
			run_seconds = run_seconds + excluded.run_seconds`,
			day, record.UserID, record.BotID, record.Source, record.Model, record.Purpose,
			record.TokensIn, record.TokensOut, record.Runs, record.RunSeconds)
		if err != nil {
			return fmt.Errorf("累加用量: %w", err)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO governance_usage_receipts(receipt_id, user_id, bot_id, payload_json) VALUES(?, ?, ?, ?)`,
			record.ReceiptID, record.UserID, record.BotID, string(payload)); err != nil {
			return fmt.Errorf("記錄用量收據去重鍵: %w", err)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO governance_receipts(id, target_user_id, payload_json) VALUES(?, ?, ?)`,
			receipt.ID, receipt.TargetUserID, string(receiptJSON)); err != nil {
			return fmt.Errorf("寫入不可變收據: %w", err)
		}
		return nil
	})
}

// Receipts 以 id 分頁回傳不可變收據；afterID 為空表示從頭開始。
func (s *Service) Receipts(ctx context.Context, afterID string, limit int) ([]protocol.Receipt, error) {
	if limit <= 0 {
		return []protocol.Receipt{}, invalidRequest("limit", "limit 必須大於零")
	}
	rows, err := s.db.Read(ctx).QueryContext(ctx,
		`SELECT payload_json FROM governance_receipts WHERE id > ? ORDER BY id ASC LIMIT ?`, afterID, limit)
	if err != nil {
		return nil, fmt.Errorf("查詢收據: %w", err)
	}
	defer rows.Close()

	receipts := []protocol.Receipt{}
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, fmt.Errorf("掃描收據: %w", err)
		}
		var receipt protocol.Receipt
		if err := json.Unmarshal([]byte(raw), &receipt); err != nil {
			return nil, fmt.Errorf("解析收據: %w", err)
		}
		receipts = append(receipts, receipt)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("讀取收據: %w", err)
	}
	return receipts, nil
}

func validateUsage(record protocol.UsageRecord) error {
	if record.ReceiptID == "" {
		return invalidRequest("receipt_id", "缺少收據識別碼")
	}
	if record.UserID == "" {
		return invalidRequest("user_id", "缺少使用者識別碼")
	}
	if record.BotID == "" {
		return invalidRequest("bot_id", "缺少 bot 識別碼")
	}
	if record.Source == "" {
		return invalidRequest("source", "缺少憑證來源")
	}
	if record.Model == "" {
		return invalidRequest("model", "缺少模型名稱")
	}
	if record.Purpose == "" {
		return invalidRequest("purpose", "缺少用途")
	}
	if record.Runs < 0 || record.RunSeconds < 0 || record.TokensIn < 0 || record.TokensOut < 0 {
		return invalidRequest("usage", "用量不得為負數")
	}
	return nil
}
