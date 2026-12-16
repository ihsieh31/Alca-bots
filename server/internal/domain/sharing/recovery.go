package sharing

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/bus"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

const (
	recoveryReceiptPageSize = 32
)

// Audit 是 sharing 收據匯入 audit 所需的能力，由 cmd 注入。
type Audit interface {
	Append(context.Context, protocol.Receipt) error
}

// Recovery 補做共享請求的公開、清理、逾期與稽核匯入。
type Recovery struct {
	db       *store.DB
	requests *Requests
	delivery DeliveryFiles
	log      Audit
	events   *bus.Client
}

// NewRecovery 建立恢復器；events 必須是綁定 sharing 的 bus client。
func NewRecovery(db *store.DB, requests *Requests, delivery DeliveryFiles, log Audit, events *bus.Client) *Recovery {
	return &Recovery{db: db, requests: requests, delivery: delivery, log: log, events: events}
}

// Recover 在啟動時呼叫，補做已核准但尚未公開的交付，並清掉孤兒暫存。
func (r *Recovery) Recover(ctx context.Context) error {
	if err := r.reconcileDeliveries(ctx); err != nil {
		return err
	}
	return r.expirePending(ctx)
}

// Tick 由 cmd 每五秒呼叫，補做逾期與稽核匯入。
func (r *Recovery) Tick(ctx context.Context) error {
	if err := r.reconcileDeliveries(ctx); err != nil {
		return err
	}
	if err := r.expirePending(ctx); err != nil {
		return err
	}
	return r.reconcileAudit(ctx)
}

func (r *Recovery) reconcileDeliveries(ctx context.Context) error {
	rows, err := r.db.Read(ctx).QueryContext(ctx,
		`SELECT r.id, r.state, r.owner_user_id, r.requester_user_id,
			COALESCE(d.published_at, '')
		FROM sharing_deliveries d JOIN sharing_access_requests r ON r.id = d.request_id
		ORDER BY d.rowid ASC`)
	if err != nil {
		return fmt.Errorf("查詢交付恢復資料: %w", err)
	}
	type delivery struct {
		requestID string
		owner     string
		requester string
	}
	approved := []delivery{}
	for rows.Next() {
		var record delivery
		var state string
		var publishedAt string
		if err := rows.Scan(&record.requestID, &state, &record.owner, &record.requester, &publishedAt); err != nil {
			_ = rows.Close()
			return fmt.Errorf("讀取交付恢復資料: %w", err)
		}
		if state == "approved" && publishedAt == "" {
			approved = append(approved, record)
		}
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("關閉交付恢復查詢: %w", err)
	}

	for _, item := range approved {
		if err := r.publishApproved(ctx, item.requestID, item.requester, item.owner); err != nil {
			return err
		}
	}

	if r.delivery == nil {
		return errors.New("sharing: 交付服務未設定")
	}
	staged, err := r.delivery.Staged(ctx)
	if err != nil {
		return fmt.Errorf("查詢暫存交付: %w", err)
	}
	for _, item := range staged {
		lock := r.requests.lock(item.RequestID)
		lock.Lock()
		var state string
		err := r.db.Read(ctx).QueryRowContext(ctx,
			`SELECT state FROM sharing_access_requests WHERE id = ?`, item.RequestID).Scan(&state)
		keep := err == nil && state == "approved"
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			lock.Unlock()
			return fmt.Errorf("查詢暫存請求: %w", err)
		}
		if !keep {
			err = r.delivery.DiscardDelivery(ctx, item.ToUserID, item.RequestID)
		}
		lock.Unlock()
		if err != nil {
			return fmt.Errorf("清理暫存交付: %w", err)
		}
	}
	return nil
}

func (r *Recovery) publishApproved(ctx context.Context, requestID, toUser, fromUser string) error {
	if r.delivery == nil {
		return errors.New("sharing: 交付服務未設定")
	}
	lock := r.requests.lock(requestID)
	lock.Lock()
	var state string
	err := r.db.Read(ctx).QueryRowContext(ctx,
		`SELECT state FROM sharing_access_requests WHERE id = ?`, requestID).Scan(&state)
	if err == nil && state != "approved" {
		lock.Unlock()
		return nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		lock.Unlock()
		return fmt.Errorf("查詢核准請求: %w", err)
	}
	if err := r.delivery.PublishDelivery(ctx, toUser, requestID); err != nil {
		lock.Unlock()
		return fmt.Errorf("公開核准交付: %w", err)
	}
	var deliveryID string
	err = r.db.Write(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx,
			`SELECT id FROM sharing_deliveries WHERE request_id = ?`, requestID).Scan(&deliveryID); err != nil {
			return fmt.Errorf("查詢交付識別碼: %w", err)
		}
		_, err := tx.ExecContext(ctx,
			`UPDATE sharing_deliveries SET published_at = ? WHERE id = ?`,
			time.Now().UTC().Truncate(time.Second).Format(time.RFC3339), deliveryID)
		return err
	})
	lock.Unlock()
	if err != nil {
		return err
	}
	return r.publishResolved(ctx, requestID, "approved", deliveryID)
}

func (r *Recovery) expirePending(ctx context.Context) error {
	rows, err := r.db.Read(ctx).QueryContext(ctx,
		requestSelect+` WHERE state = 'pending' ORDER BY rowid ASC`)
	if err != nil {
		return fmt.Errorf("查詢待處理請求: %w", err)
	}
	pending := []string{}
	for rows.Next() {
		record, err := scanRequest(rows)
		if err != nil {
			_ = rows.Close()
			return fmt.Errorf("讀取待處理請求: %w", err)
		}
		if record.expired() {
			pending = append(pending, record.id)
		}
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("關閉待處理查詢: %w", err)
	}

	for _, requestID := range pending {
		lock := r.requests.lock(requestID)
		lock.Lock()
		var changed bool
		err := r.db.Write(ctx, func(tx *sql.Tx) error {
			record, err := scanRequest(tx.QueryRowContext(ctx, requestSelect+` WHERE id = ?`, requestID))
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			if record.state != "pending" || !record.expired() {
				return nil
			}
			res, err := tx.ExecContext(ctx,
				`UPDATE sharing_access_requests SET state = 'expired', decided_at = ?
				WHERE id = ? AND state = 'pending'`,
				time.Now().UTC().Truncate(time.Second).Format(time.RFC3339), requestID)
			if err != nil {
				return fmt.Errorf("標記請求逾期: %w", err)
			}
			affected, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if affected == 0 {
				return nil
			}
			receipt, err := newReceipt("access.resolved", record.requesterUserID, record.ownerUserID, map[string]string{
				"request_id": requestID, "outcome": "expired",
			})
			if err != nil {
				return err
			}
			if err := insertReceipt(ctx, tx, receipt); err != nil {
				return err
			}
			changed = true
			return nil
		})
		lock.Unlock()
		if err != nil {
			return err
		}
		if changed {
			if err := r.publishResolved(ctx, requestID, "expired", ""); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *Recovery) reconcileAudit(ctx context.Context) error {
	if r.log == nil {
		return errors.New("sharing: audit 服務未設定")
	}
	after := recoveryCursor{}
	seen := map[string]bool{}
	for {
		receipts, err := r.receiptRows(ctx, after, recoveryReceiptPageSize)
		if err != nil {
			return err
		}
		if len(receipts) == 0 {
			return nil
		}
		for _, receipt := range receipts {
			if seen[receipt.ID] {
				continue
			}
			if err := r.log.Append(ctx, receipt); err != nil {
				return fmt.Errorf("匯入 sharing 收據 %s: %w", receipt.ID, err)
			}
			seen[receipt.ID] = true
		}
		lastID := receipts[len(receipts)-1].ID
		var rowid int64
		if err := r.db.Read(ctx).QueryRowContext(ctx,
			`SELECT rowid FROM sharing_access_receipts WHERE id = ?`, lastID).Scan(&rowid); err != nil {
			return fmt.Errorf("讀取收據游標: %w", err)
		}
		after = recoveryCursor{rowid: rowid}
	}
}

func (r *Recovery) publishResolved(ctx context.Context, requestID, outcome, deliveryID string) error {
	if r.events == nil {
		return errors.New("sharing: 事件 client 不可為 nil")
	}
	payload, err := bus.MarshalPayload(bus.AccessResolvedEvent{
		RequestID: requestID, Outcome: outcome, DeliveryID: nullablePointer(deliveryID),
	})
	if err != nil {
		return fmt.Errorf("序列化 access.resolved: %w", err)
	}
	event, err := bus.NewEvent(bus.AccessResolved, nil, payload)
	if err != nil {
		return fmt.Errorf("建立 access.resolved: %w", err)
	}
	if err := r.events.Publish(ctx, event); err != nil {
		return fmt.Errorf("發出 access.resolved: %w", err)
	}
	return nil
}

type recoveryCursor struct{ rowid int64 }

func (r *Recovery) receiptRows(ctx context.Context, after recoveryCursor, limit int) ([]protocol.Receipt, error) {
	if limit <= 0 {
		return []protocol.Receipt{}, nil
	}
	rows, err := r.db.Read(ctx).QueryContext(ctx,
		`SELECT payload_json FROM sharing_access_receipts
		WHERE rowid > ? ORDER BY rowid ASC LIMIT ?`, after.rowid, limit)
	if err != nil {
		return nil, fmt.Errorf("查詢 sharing 收據: %w", err)
	}
	defer rows.Close()
	result := []protocol.Receipt{}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, fmt.Errorf("讀取 sharing 收據: %w", err)
		}
		receipt, err := decodeRecoveryReceipt(raw)
		if err != nil {
			return nil, err
		}
		result = append(result, receipt)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("讀取 sharing 收據: %w", err)
	}
	return result, nil
}

func decodeRecoveryReceipt(raw []byte) (protocol.Receipt, error) {
	var receipt protocol.Receipt
	if err := json.Unmarshal(raw, &receipt); err != nil {
		return protocol.Receipt{}, fmt.Errorf("解析 sharing 收據: %w", err)
	}
	return receipt, nil
}
