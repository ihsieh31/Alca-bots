package sharing

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/domain/files"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/bus"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

// DeliveryFiles 是 Sharing 交付所需的 files 能力，由 T31 的恢復器一併使用。
type DeliveryFiles interface {
	StageDelivery(context.Context, string, string, string, []string) ([]protocol.FileHash, error)
	PublishDelivery(context.Context, string, string) error
	DiscardDelivery(context.Context, string, string) error
	OpenDelivery(context.Context, string, string, string, string) (io.ReadCloser, error)
	Staged(context.Context) ([]files.StagedDelivery, error)
}

// Decisions 擁有核准、拒絕與交付下載的授權判斷。
type Decisions struct {
	db       *store.DB
	requests *Requests
	delivery DeliveryFiles
	events   *bus.Client
}

// NewDecisions 建立決定用例；events 必須是綁定 sharing 的 bus client。
func NewDecisions(db *store.DB, requests *Requests, delivery DeliveryFiles, events *bus.Client) *Decisions {
	return &Decisions{db: db, requests: requests, delivery: delivery, events: events}
}

type decisionRow struct {
	requestID     string
	requesterID   string
	requesterName string
	ownerID       string
	ownerName     string
	state         string
	decidedAt     string
	deliveryID    string
	expiresAt     string
	requestHash   string
	decisionKey   string
	decisionHash  string
	description   string
	reason        string
	sourceRunID   string
	pathsJSON     string
	createdAt     string
	filesJSON     string
	publishedAt   sql.NullString
	fromUserID    string
	toUserID      string
}

const decisionSelect = `SELECT id, requester_user_id, owner_user_id, state,
	COALESCE(decided_at, ''), COALESCE(delivery_id, ''), expires_at, request_hash,
	COALESCE(decision_key, ''), COALESCE(decision_hash, ''),
	description, reason, COALESCE(source_run_id, ''), paths_json, created_at
	FROM sharing_access_requests`

func scanDecisionRow(row rowScanner) (decisionRow, error) {
	var record decisionRow
	err := row.Scan(
		&record.requestID, &record.requesterID, &record.ownerID, &record.state,
		&record.decidedAt, &record.deliveryID, &record.expiresAt, &record.requestHash,
		&record.decisionKey, &record.decisionHash,
		&record.description, &record.reason, &record.sourceRunID, &record.pathsJSON, &record.createdAt,
	)
	if err != nil {
		return decisionRow{}, err
	}
	return record, nil
}

func (row decisionRow) expired() bool {
	expiresAt, err := time.Parse(time.RFC3339, row.expiresAt)
	return err == nil && !time.Now().UTC().Before(expiresAt)
}

func (row decisionRow) public() protocol.AccessRequest {
	createdAt, _ := time.Parse(time.RFC3339, row.createdAt)
	expiresAt, _ := time.Parse(time.RFC3339, row.expiresAt)
	paths := []string{}
	_ = json.Unmarshal([]byte(row.pathsJSON), &paths)
	return protocol.AccessRequest{
		ID:              row.requestID,
		RequesterUserID: row.requesterID,
		RequesterName:   row.requesterName,
		OwnerUserID:     row.ownerID,
		OwnerName:       row.ownerName,
		Description:     row.description,
		Reason:          row.reason,
		SourceRunID:     row.sourceRunID,
		State:           row.state,
		DeliveryID:      row.deliveryID,
		Paths:           paths,
		CreatedAt:       createdAt,
		ExpiresAt:       expiresAt,
	}
}

func splitPaths(raw string) []string {
	paths := []string{}
	_ = json.Unmarshal([]byte(raw), &paths)
	return paths
}

func (d *Decisions) deliveryManifest(ctx context.Context, deliveryID string) ([]protocol.FileHash, error) {
	var raw string
	if err := d.db.Read(ctx).QueryRowContext(ctx,
		`SELECT files_json FROM sharing_deliveries WHERE id = ?`, deliveryID).Scan(&raw); err != nil {
		return nil, fmt.Errorf("查詢交付 manifest: %w", err)
	}
	files := []protocol.FileHash{}
	if err := json.Unmarshal([]byte(raw), &files); err != nil {
		return nil, fmt.Errorf("解析交付 manifest: %w", err)
	}
	return files, nil
}

func (d *Decisions) attachDecisionDelivery(ctx context.Context, request *protocol.AccessRequest) error {
	items, err := d.requests.attachDeliveries(ctx, []protocol.AccessRequest{*request})
	if err != nil {
		return err
	}
	*request = items[0]
	return nil
}

func insertDecisionReceipt(ctx context.Context, tx *sql.Tx, kind, actorID, targetID, requestID, deliveryID string, detail map[string]string) error {
	receipt, err := newReceipt(kind, actorID, targetID, detail)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(receipt)
	if err != nil {
		return fmt.Errorf("序列化 sharing 收據: %w", err)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO sharing_access_receipts(
		id, request_id, delivery_id, kind, actor_user_id, target_user_id, ts, payload_json
	) VALUES(?, ?, ?, ?, ?, ?, ?, ?)`,
		receipt.ID, requestID, nullable(deliveryID), kind, actorID, targetID,
		receipt.TS.Format(time.RFC3339), string(payload),
	)
	if err != nil {
		return fmt.Errorf("寫入 sharing 收據: %w", err)
	}
	return nil
}

func decisionError(code, messageKey string) error {
	return &protocol.Error{Code: code, MessageKey: messageKey}
}

func decisionFingerprint(key string, selection []string, hashes []protocol.FileHash) (string, error) {
	canonical, err := json.Marshal(struct {
		Key       string              `json:"key"`
		Selection []string            `json:"selection"`
		Hashes    []protocol.FileHash `json:"hashes"`
	}{key, selection, hashes})
	if err != nil {
		return "", fmt.Errorf("計算決定指紋: %w", err)
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:]), nil
}

func decisionKey(d protocol.Decision) string {
	if d.ClientID != "" {
		return d.ClientID
	}
	return d.Mode
}

// DecideRequest 由請求的 owner 核准或拒絕；M1 只接受 once。
// 核准會先請 files 暫存檔案，再在自己的交易寫下終態與收據，提交後才公開檔案。
func (d *Decisions) DecideRequest(ctx context.Context, owner protocol.Principal, requestID string, decision protocol.Decision) (protocol.AccessRequest, error) {
	if owner.UserID == "" || requestID == "" || decision.Mode != "once" || decision.Approve && len(decision.Selection) == 0 {
		return protocol.AccessRequest{}, decisionError("invalid_request", "errors.invalid_request")
	}
	if d.requests == nil || d.requests.users == nil {
		return protocol.AccessRequest{}, errors.New("sharing: 請求用例未設定")
	}
	lock := d.requests.lock(requestID)
	lock.Lock()
	defer lock.Unlock()

	key := decisionKey(decision)
	current, err := scanDecisionRow(d.db.Read(ctx).QueryRowContext(ctx,
		decisionSelect+` WHERE id = ?`, requestID))
	if errors.Is(err, sql.ErrNoRows) || (err == nil && current.ownerID != owner.UserID) {
		return protocol.AccessRequest{}, decisionError("not_found", "errors.not_found")
	}
	if err != nil {
		return protocol.AccessRequest{}, fmt.Errorf("查詢存取請求: %w", err)
	}

	if current.state != "pending" {
		expectedState := "denied"
		if decision.Approve {
			expectedState = "approved"
		}
		if current.state != expectedState || current.decisionKey != key {
			return protocol.AccessRequest{}, decisionError("conflict", "errors.decision_conflict")
		}
		var hashes []protocol.FileHash
		if current.deliveryID != "" {
			manifest, err := d.deliveryManifest(ctx, current.deliveryID)
			if err != nil {
				return protocol.AccessRequest{}, err
			}
			hashes = manifest
		}
		expected, err := decisionFingerprint(key, decision.Selection, hashes)
		if err != nil {
			return protocol.AccessRequest{}, err
		}
		if current.decisionHash != expected {
			return protocol.AccessRequest{}, decisionError("conflict", "errors.decision_conflict")
		}
		result := current.public()
		if err := d.attachDecisionDelivery(ctx, &result); err != nil {
			return protocol.AccessRequest{}, err
		}
		return result, nil
	}

	var hashes []protocol.FileHash
	if decision.Approve {
		if _, err := d.requests.users.GetUser(ctx, current.requesterID); err != nil {
			return protocol.AccessRequest{}, decisionError("not_found", "errors.not_found")
		}
		hashes, err = d.delivery.StageDelivery(ctx, current.ownerID, current.requesterID, requestID, decision.Selection)
		if err != nil {
			if errors.Is(err, files.ErrConflict) {
				return protocol.AccessRequest{}, decisionError("conflict", "errors.decision_conflict")
			}
			if errors.Is(err, files.ErrNotFound) || errors.Is(err, files.ErrInvalidPath) {
				return protocol.AccessRequest{}, decisionError("invalid_request", "errors.invalid_request")
			}
			return protocol.AccessRequest{}, fmt.Errorf("暫存交付檔案: %w", err)
		}
	}
	hash, err := decisionFingerprint(key, decision.Selection, hashes)
	if err != nil {
		return protocol.AccessRequest{}, err
	}

	var result protocol.AccessRequest
	terminal := false
	publish := false
	deliveryID := ""
	err = d.db.Write(ctx, func(tx *sql.Tx) error {
		record, err := scanDecisionRow(tx.QueryRowContext(ctx, decisionSelect+` WHERE id = ?`, requestID))
		if errors.Is(err, sql.ErrNoRows) {
			return decisionError("not_found", "errors.not_found")
		}
		if err != nil {
			return err
		}
		if record.ownerID != owner.UserID {
			return decisionError("not_found", "errors.not_found")
		}
		if record.state != "pending" || record.expired() {
			if record.state != "pending" && record.decisionKey == key && record.decisionHash == hash {
				result = record.public()
				return nil
			}
			return decisionError("conflict", "errors.decision_conflict")
		}
		if decision.Approve {
			if len(hashes) == 0 {
				return decisionError("invalid_request", "errors.invalid_request")
			}
			deliveryID, err = protocol.NewID("del")
			if err != nil {
				return fmt.Errorf("產生交付識別碼: %w", err)
			}
			manifest, err := json.Marshal(hashes)
			if err != nil {
				return fmt.Errorf("序列化交付 manifest: %w", err)
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO sharing_deliveries(
				id, request_id, from_user_id, to_user_id, files_json, published_at
			) VALUES(?, ?, ?, ?, ?, NULL)`,
				deliveryID, requestID, record.ownerID, record.requesterID, string(manifest),
			); err != nil {
				return fmt.Errorf("寫入交付: %w", err)
			}
		}
		now := time.Now().UTC().Truncate(time.Second)
		outcome := "denied"
		state := "denied"
		if decision.Approve {
			outcome = "approved"
			state = "approved"
		}
		res, err := tx.ExecContext(ctx, `UPDATE sharing_access_requests
			SET state = ?, decided_at = ?, decision_key = ?, decision_hash = ?, delivery_id = ?
			WHERE id = ? AND state = 'pending'`,
			state, now.Format(time.RFC3339), key, hash, nullable(deliveryID), requestID,
		)
		if err != nil {
			return fmt.Errorf("更新決定: %w", err)
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("檢查決定結果: %w", err)
		}
		if affected == 0 {
			return decisionError("conflict", "errors.decision_conflict")
		}
		if err := insertDecisionReceipt(ctx, tx, "access.resolved", owner.UserID,
			record.requesterID, requestID, deliveryID, map[string]string{
				"request_id": requestID, "outcome": outcome, "delivery_id": deliveryID,
			}); err != nil {
			return err
		}
		result = record.public()
		result.State = state
		if decision.Approve {
			result.DeliveryID = deliveryID
			result.Delivery = &protocol.Delivery{
				ID:         deliveryID,
				RequestID:  requestID,
				FromUserID: record.ownerID,
				ToUserID:   record.requesterID,
				Files:      append([]protocol.FileHash(nil), hashes...),
			}
			publish = true
		}
		terminal = true
		return nil
	})
	if err != nil {
		return protocol.AccessRequest{}, err
	}
	if !terminal {
		return result, nil
	}

	if publish && d.delivery == nil {
		return protocol.AccessRequest{}, errors.New("sharing: 交付服務未設定")
	}
	if publish {
		if err := d.delivery.PublishDelivery(ctx, current.requesterID, requestID); err != nil {
			return protocol.AccessRequest{}, fmt.Errorf("公開交付: %w", err)
		}
		if err := d.db.Write(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE sharing_deliveries SET published_at = ? WHERE id = ?`,
				time.Now().UTC().Truncate(time.Second).Format(time.RFC3339), deliveryID)
			return err
		}); err != nil {
			return protocol.AccessRequest{}, fmt.Errorf("記錄公開時間: %w", err)
		}
	}
	if err := d.publishResolved(ctx, requestID, result.State, result.DeliveryID); err != nil {
		return protocol.AccessRequest{}, err
	}
	items, err := d.requests.attachDeliveries(ctx, []protocol.AccessRequest{result})
	if err != nil {
		return protocol.AccessRequest{}, err
	}
	return items[0], nil
}

func (d *Decisions) publishResolved(ctx context.Context, requestID, state, deliveryID string) error {
	if d.events == nil {
		return errors.New("sharing: 事件 client 不可為 nil")
	}
	payload, err := bus.MarshalPayload(bus.AccessResolvedEvent{
		RequestID: requestID, Outcome: state, DeliveryID: nullablePointer(deliveryID),
	})
	if err != nil {
		return fmt.Errorf("序列化 access.resolved: %w", err)
	}
	event, err := bus.NewEvent(bus.AccessResolved, nil, payload)
	if err != nil {
		return fmt.Errorf("建立 access.resolved: %w", err)
	}
	if err := d.events.Publish(ctx, event); err != nil {
		return fmt.Errorf("發出 access.resolved: %w", err)
	}
	return nil
}

func nullablePointer(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

type deliveryRow struct {
	id          string
	requestID   string
	fromUserID  string
	toUserID    string
	filesJSON   string
	publishedAt sql.NullString
	state       string
}

func scanDeliveryRow(row rowScanner) (deliveryRow, error) {
	var record deliveryRow
	err := row.Scan(
		&record.id, &record.requestID, &record.fromUserID, &record.toUserID, &record.filesJSON,
		&record.publishedAt, &record.state,
	)
	if err != nil {
		return deliveryRow{}, err
	}
	return record, nil
}

func (d *Decisions) deliveryFor(ctx context.Context, p protocol.Principal, id string) (deliveryRow, error) {
	if p.UserID == "" || id == "" {
		return deliveryRow{}, decisionError("not_found", "errors.not_found")
	}
	record, err := scanDeliveryRow(d.db.Read(ctx).QueryRowContext(ctx,
		`SELECT d.id, d.request_id, d.from_user_id, d.to_user_id, d.files_json, d.published_at, r.state
		FROM sharing_deliveries d JOIN sharing_access_requests r ON r.id = d.request_id WHERE d.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) || (err == nil && record.toUserID != p.UserID) {
		return deliveryRow{}, decisionError("not_found", "errors.not_found")
	}
	if err != nil {
		return deliveryRow{}, fmt.Errorf("查詢交付: %w", err)
	}
	return record, nil
}

// GetDelivery 只對交付的 to_user_id 公開已核准且已公開的 manifest。
func (d *Decisions) GetDelivery(ctx context.Context, p protocol.Principal, id string) (protocol.Delivery, error) {
	record, err := d.deliveryFor(ctx, p, id)
	if err != nil {
		return protocol.Delivery{}, err
	}
	if record.state != "approved" || !record.publishedAt.Valid {
		return protocol.Delivery{}, decisionError("not_found", "errors.not_found")
	}
	files := []protocol.FileHash{}
	if err := json.Unmarshal([]byte(record.filesJSON), &files); err != nil {
		return protocol.Delivery{}, fmt.Errorf("解析交付 manifest: %w", err)
	}
	publishedAt, err := time.Parse(time.RFC3339, record.publishedAt.String)
	if err != nil {
		return protocol.Delivery{}, fmt.Errorf("解析公開時間: %w", err)
	}
	return protocol.Delivery{
		ID:          record.id,
		RequestID:   record.requestID,
		FromUserID:  record.fromUserID,
		ToUserID:    record.toUserID,
		Files:       files,
		PublishedAt: &publishedAt,
	}, nil
}

// Download 先寫入「已授權下載」收據，再請 files 做完整 hash 校驗後開檔。
// 即使檔案為空或校驗失敗，授權證據仍留在 Sharing 的收據表。
func (d *Decisions) Download(ctx context.Context, p protocol.Principal, deliveryID, name string) (io.ReadCloser, protocol.FileHash, error) {
	record, err := d.deliveryFor(ctx, p, deliveryID)
	if err != nil {
		return nil, protocol.FileHash{}, err
	}
	if record.state != "approved" || !record.publishedAt.Valid {
		return nil, protocol.FileHash{}, decisionError("not_found", "errors.not_found")
	}
	manifest := []protocol.FileHash{}
	if err := json.Unmarshal([]byte(record.filesJSON), &manifest); err != nil {
		return nil, protocol.FileHash{}, fmt.Errorf("解析交付 manifest: %w", err)
	}
	var file protocol.FileHash
	found := false
	for _, item := range manifest {
		if item.Name == name {
			file = item
			found = true
			break
		}
	}
	if !found {
		return nil, protocol.FileHash{}, decisionError("not_found", "errors.not_found")
	}

	lock := d.requests.lock(record.requestID)
	lock.Lock()
	receiptErr := d.db.Write(ctx, func(tx *sql.Tx) error {
		return insertDecisionReceipt(ctx, tx, "downloaded", p.UserID, record.fromUserID,
			record.requestID, deliveryID, map[string]string{
				"request_id": record.requestID, "delivery_id": deliveryID, "name": name,
			})
	})
	lock.Unlock()
	if receiptErr != nil {
		return nil, protocol.FileHash{}, fmt.Errorf("寫入下載收據: %w", receiptErr)
	}

	reader, err := d.delivery.OpenDelivery(ctx, p.UserID, record.requestID, name, file.SHA256)
	if err != nil {
		var protocolErr *protocol.Error
		if errors.As(err, &protocolErr) {
			return nil, protocol.FileHash{}, err
		}
		if errors.Is(err, files.ErrConflict) {
			return nil, protocol.FileHash{}, decisionError("conflict", "errors.download_hash_mismatch")
		}
		if errors.Is(err, files.ErrNotFound) {
			return nil, protocol.FileHash{}, decisionError("not_found", "errors.not_found")
		}
		return nil, protocol.FileHash{}, fmt.Errorf("讀取交付檔案: %w", err)
	}
	return reader, file, nil
}
