package sharing

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"sync"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/bus"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

//go:embed schema
var schemaFS embed.FS

// Users 由 identity 提供，只看使用者是否 active。
type Users interface {
	GetUser(context.Context, string) (protocol.User, error)
}

// SourceRuns 由 orchestrator 實作，組裝層注入；sharing 不匯入 orchestrator。
type SourceRuns interface {
	OwnsRun(context.Context, protocol.Principal, string) error
}

// ErrNotFound 表示請求不存在或對目前身份不存在。
var ErrNotFound = errors.New("sharing: 找不到請求")

// Requests 是 sharing 擁有請求、投影與授權判斷的用例集合。
type Requests struct {
	db     *store.DB
	users  Users
	runs   SourceRuns
	events *bus.Client
	locks  sync.Map
}

// NewRequests 建立請求用例；events 必須是綁定 sharing 的 bus client。
func NewRequests(db *store.DB, users Users, runs SourceRuns, events *bus.Client) *Requests {
	return &Requests{db: db, users: users, runs: runs, events: events}
}

// Migrations 回傳 sharing 模組自己的 migration set。
func Migrations() store.MigrationSet {
	return store.MigrationSet{Module: "sharing", Layer: 4, FS: schemaFS}
}

//go:embed m4/schema/002_grants.sql
var grantSchema embed.FS

// MigrationsGrants is only included by compositions that enable file grants.
func MigrationsGrants() store.MigrationSet {
	schema, err := fs.Sub(grantSchema, "m4")
	if err != nil {
		panic(err)
	}
	return store.MigrationSet{Module: "sharing", Layer: 4, FS: schema}
}

func (r *Requests) lock(requestID string) *sync.Mutex {
	value, _ := r.locks.LoadOrStore(requestID, &sync.Mutex{})
	return value.(*sync.Mutex)
}

// RequestFiles 建立或重送跨人檔案請求。
func (r *Requests) RequestFiles(ctx context.Context, asker protocol.Principal, spec protocol.RequestSpec) (protocol.AccessRequest, error) {
	if asker.UserID == "" || spec.ClientID == "" || spec.OwnerUserID == "" || spec.OwnerUserID == asker.UserID || spec.Description == "" || spec.Reason == "" || len(spec.Paths) == 0 {
		return protocol.AccessRequest{}, requestError("invalid_request", "errors.invalid_request")
	}
	if _, err := r.users.GetUser(ctx, asker.UserID); err != nil {
		return protocol.AccessRequest{}, requestError("not_found", "errors.not_found")
	}
	owner, err := r.users.GetUser(ctx, spec.OwnerUserID)
	if err != nil || owner.State != "active" {
		return protocol.AccessRequest{}, requestError("not_found", "errors.not_found")
	}
	if spec.SourceRunID != "" {
		if err := r.runs.OwnsRun(ctx, asker, spec.SourceRunID); err != nil {
			return protocol.AccessRequest{}, requestError("not_found", "errors.not_found")
		}
	}

	fingerprint, err := requestFingerprint(asker.UserID, spec)
	if err != nil {
		return protocol.AccessRequest{}, err
	}
	pathsJSON, err := json.Marshal(spec.Paths)
	if err != nil {
		return protocol.AccessRequest{}, fmt.Errorf("序列化請求路徑: %w", err)
	}
	now := time.Now().UTC()
	createdAt := now.Format(time.RFC3339)
	expiresAt := now.Add(7 * 24 * time.Hour).Format(time.RFC3339)

	var created protocol.AccessRequest
	newRequest := false
	err = r.db.Write(ctx, func(tx *sql.Tx) error {
		existing, err := scanRequest(tx.QueryRowContext(ctx,
			requestSelect+` WHERE requester_user_id = ? AND client_id = ?`, asker.UserID, spec.ClientID,
		))
		if err == nil {
			if existing.requestHash != fingerprint {
				return requestError("conflict", "errors.request_conflict")
			}
			created = existing.public()
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		id, err := protocol.NewID("req")
		if err != nil {
			return fmt.Errorf("產生請求識別碼: %w", err)
		}
		created = protocol.AccessRequest{
			ID:              id,
			RequesterUserID: asker.UserID,
			OwnerUserID:     spec.OwnerUserID,
			Description:     spec.Description,
			Reason:          spec.Reason,
			SourceRunID:     spec.SourceRunID,
			State:           "pending",
			Paths:           append([]string(nil), spec.Paths...),
			CreatedAt:       now.Truncate(time.Second),
			ExpiresAt:       now.Add(7 * 24 * time.Hour).Truncate(time.Second),
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO sharing_access_requests(
			id, client_id, requester_user_id, requester_bot_id, owner_user_id,
			description, paths_json, reason, source_run_id, state,
			created_at, expires_at, request_hash
		) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, 'pending', ?, ?, ?)`,
			id, spec.ClientID, asker.UserID, nil, spec.OwnerUserID,
			spec.Description, string(pathsJSON), spec.Reason, nullable(spec.SourceRunID),
			createdAt, expiresAt, fingerprint,
		); err != nil {
			return fmt.Errorf("寫入存取請求: %w", err)
		}
		newRequest = true
		receipt, err := newReceipt("access.requested", asker.UserID, spec.OwnerUserID, map[string]string{
			"request_id": id, "owner_user_id": spec.OwnerUserID,
		})
		if err != nil {
			return err
		}
		return insertReceipt(ctx, tx, receipt)
	})
	if err != nil {
		return protocol.AccessRequest{}, err
	}
	if newRequest {
		if err := r.publishRequested(ctx, created); err != nil {
			return protocol.AccessRequest{}, err
		}
	}
	items, err := r.attachDeliveries(ctx, []protocol.AccessRequest{created})
	if err != nil {
		return protocol.AccessRequest{}, err
	}
	return items[0], nil
}

// ListRequests 回傳 requester 或 owner 相關的請求投影，不跨人揭露來源 run。
func (r *Requests) ListRequests(ctx context.Context, p protocol.Principal) ([]protocol.AccessRequest, error) {
	if p.UserID == "" {
		return nil, requestError("not_found", "errors.not_found")
	}
	rows, err := r.db.Read(ctx).QueryContext(ctx,
		requestSelect+` WHERE requester_user_id = ? OR owner_user_id = ? ORDER BY created_at ASC, id ASC`, p.UserID, p.UserID,
	)
	if err != nil {
		return nil, fmt.Errorf("查詢存取請求: %w", err)
	}
	defer rows.Close()
	requests := []protocol.AccessRequest{}
	for rows.Next() {
		record, err := scanRequest(rows)
		if err != nil {
			return nil, err
		}
		requests = append(requests, record.viewFor(p.UserID))
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("讀取存取請求: %w", err)
	}
	return r.attachDeliveries(ctx, requests)
}

// GetRequest 回傳單一請求的視角投影。
func (r *Requests) GetRequest(ctx context.Context, p protocol.Principal, id string) (protocol.AccessRequest, error) {
	if p.UserID == "" || id == "" {
		return protocol.AccessRequest{}, requestError("not_found", "errors.not_found")
	}
	record, err := scanRequest(r.db.Read(ctx).QueryRowContext(ctx, requestSelect+` WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.AccessRequest{}, requestError("not_found", "errors.not_found")
	}
	if err != nil {
		return protocol.AccessRequest{}, err
	}
	if record.requesterUserID != p.UserID && record.ownerUserID != p.UserID {
		return protocol.AccessRequest{}, requestError("not_found", "errors.not_found")
	}
	items, err := r.attachDeliveries(ctx, []protocol.AccessRequest{record.viewFor(p.UserID)})
	if err != nil {
		return protocol.AccessRequest{}, err
	}
	return items[0], nil
}

// CancelRequest 只有 requester 能撤回 pending 請求，收據與狀態同一交易。
func (r *Requests) CancelRequest(ctx context.Context, p protocol.Principal, id string) (protocol.AccessRequest, error) {
	if p.UserID == "" || id == "" {
		return protocol.AccessRequest{}, requestError("not_found", "errors.not_found")
	}
	lock := r.lock(id)
	lock.Lock()
	defer lock.Unlock()

	var result protocol.AccessRequest
	changed := false
	err := r.db.Write(ctx, func(tx *sql.Tx) error {
		record, err := scanRequest(tx.QueryRowContext(ctx, requestSelect+` WHERE id = ?`, id))
		if errors.Is(err, sql.ErrNoRows) {
			return requestError("not_found", "errors.not_found")
		}
		if err != nil {
			return err
		}
		if record.requesterUserID != p.UserID {
			return requestError("not_found", "errors.not_found")
		}
		switch record.state {
		case "cancelled":
			result = record.public() // 重送撤回回到同一終態
			return nil
		case "pending":
		default:
			return requestError("conflict", "errors.decision_conflict")
		}
		if err := tx.QueryRowContext(ctx,
			`SELECT expires_at FROM sharing_access_requests WHERE id = ?`, id,
		).Scan(&record.expiresAt); err != nil {
			return fmt.Errorf("查詢請求期限: %w", err)
		}
		if record.expired() {
			return requestError("conflict", "errors.decision_conflict")
		}
		now := time.Now().UTC().Truncate(time.Second)
		res, err := tx.ExecContext(ctx,
			`UPDATE sharing_access_requests SET state = 'cancelled', decided_at = ? WHERE id = ? AND state = 'pending'`,
			now.Format(time.RFC3339), id,
		)
		if err != nil {
			return fmt.Errorf("撤回存取請求: %w", err)
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("檢查撤回結果: %w", err)
		}
		if affected == 0 {
			return requestError("conflict", "errors.decision_conflict")
		}
		record.state = "cancelled"
		record.decidedAt = now.Format(time.RFC3339)
		receipt, err := newReceipt("access.resolved", p.UserID, record.ownerUserID, map[string]string{
			"request_id": id, "outcome": "cancelled",
		})
		if err != nil {
			return err
		}
		if err := insertReceipt(ctx, tx, receipt); err != nil {
			return err
		}
		result = record.public()
		changed = true
		return nil
	})
	if err != nil {
		return protocol.AccessRequest{}, err
	}
	if changed {
		if err := r.publishResolved(ctx, id, "cancelled", nil); err != nil {
			return protocol.AccessRequest{}, err
		}
	}
	items, err := r.attachDeliveries(ctx, []protocol.AccessRequest{result})
	if err != nil {
		return protocol.AccessRequest{}, err
	}
	return items[0], nil
}

// Receipts 回傳不可變收據，audit 以 ID 去重。
func (r *Requests) Receipts(ctx context.Context, afterID string, limit int) ([]protocol.Receipt, error) {
	receipts := []protocol.Receipt{}
	if limit <= 0 {
		return receipts, nil
	}
	rows, err := r.db.Read(ctx).QueryContext(ctx,
		`SELECT payload_json FROM sharing_access_receipts WHERE id > ? ORDER BY id ASC LIMIT ?`, afterID, limit,
	)
	if err != nil {
		return nil, fmt.Errorf("查詢 sharing 收據: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			return nil, fmt.Errorf("讀取 sharing 收據: %w", err)
		}
		var receipt protocol.Receipt
		if err := json.Unmarshal(payload, &receipt); err != nil {
			return nil, fmt.Errorf("解析 sharing 收據: %w", err)
		}
		receipts = append(receipts, receipt)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("讀取 sharing 收據: %w", err)
	}
	return receipts, nil
}

// CanRead 在 M1 只承認本人；跨人讀取一律走核准後的交付複本。
func (r *Requests) CanRead(_ context.Context, p protocol.Principal, ownerID, path string) (bool, string) {
	if p.UserID == "" || path == "" || p.UserID != ownerID {
		return false, "sharing.m1_cross_user_read_disabled"
	}
	return true, ""
}

const requestSelect = `SELECT id, requester_user_id, owner_user_id, description, reason,
	COALESCE(source_run_id, ''), state, COALESCE(decided_at, ''), COALESCE(delivery_id, ''),
	paths_json, created_at, expires_at, request_hash
	FROM sharing_access_requests`

type requestRow struct {
	id              string
	requesterUserID string
	requesterName   string
	ownerUserID     string
	ownerName       string
	description     string
	reason          string
	sourceRunID     string
	state           string
	decidedAt       string
	deliveryID      string
	pathsJSON       string
	createdAt       string
	expiresAt       string
	requestHash     string
}

func (row requestRow) expired() bool {
	expiresAt, err := time.Parse(time.RFC3339, row.expiresAt)
	return err == nil && !time.Now().UTC().Before(expiresAt)
}

func (row requestRow) public() protocol.AccessRequest {
	createdAt, _ := time.Parse(time.RFC3339, row.createdAt)
	expiresAt, _ := time.Parse(time.RFC3339, row.expiresAt)
	paths := []string{}
	_ = json.Unmarshal([]byte(row.pathsJSON), &paths)
	return protocol.AccessRequest{
		ID:              row.id,
		RequesterUserID: row.requesterUserID,
		RequesterName:   row.requesterName,
		OwnerUserID:     row.ownerUserID,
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

func (row requestRow) viewFor(userID string) protocol.AccessRequest {
	result := row.public()
	if userID != row.requesterUserID {
		result.SourceRunID = ""
	}
	return result
}

type rowScanner interface {
	Scan(...any) error
}

func scanRequest(row rowScanner) (requestRow, error) {
	var record requestRow
	err := row.Scan(
		&record.id, &record.requesterUserID, &record.ownerUserID, &record.description, &record.reason,
		&record.sourceRunID, &record.state, &record.decidedAt, &record.deliveryID, &record.pathsJSON,
		&record.createdAt, &record.expiresAt, &record.requestHash,
	)
	if err != nil {
		return requestRow{}, err
	}
	return record, nil
}

func (r *Requests) attachDeliveries(ctx context.Context, requests []protocol.AccessRequest) ([]protocol.AccessRequest, error) {
	names := map[string]string{}
	fillName := func(field *string, userID string) {
		if *field != "" || userID == "" {
			return
		}
		if _, seen := names[userID]; !seen {
			names[userID] = ""
			if user, err := r.users.GetUser(ctx, userID); err == nil {
				names[userID] = user.DisplayName
			}
		}
		*field = names[userID]
	}
	for index := range requests {
		fillName(&requests[index].RequesterName, requests[index].RequesterUserID)
		fillName(&requests[index].OwnerName, requests[index].OwnerUserID)
	}
	for index := range requests {
		if requests[index].DeliveryID == "" {
			continue
		}
		var row struct {
			id          string
			requestID   string
			fromUserID  string
			toUserID    string
			filesJSON   string
			publishedAt sql.NullString
		}
		err := r.db.Read(ctx).QueryRowContext(ctx,
			`SELECT id, request_id, from_user_id, to_user_id, files_json, published_at FROM sharing_deliveries WHERE id = ?`,
			requests[index].DeliveryID,
		).Scan(&row.id, &row.requestID, &row.fromUserID, &row.toUserID, &row.filesJSON, &row.publishedAt)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("查詢交付: %w", err)
		}
		files := []protocol.FileHash{}
		if err := json.Unmarshal([]byte(row.filesJSON), &files); err != nil {
			return nil, fmt.Errorf("解析交付 manifest: %w", err)
		}
		delivery := &protocol.Delivery{
			ID:         row.id,
			RequestID:  row.requestID,
			FromUserID: row.fromUserID,
			ToUserID:   row.toUserID,
			Files:      files,
		}
		if row.publishedAt.Valid {
			publishedAt, err := time.Parse(time.RFC3339, row.publishedAt.String)
			if err != nil {
				return nil, fmt.Errorf("解析交付時間: %w", err)
			}
			delivery.PublishedAt = &publishedAt
		}
		requests[index].Delivery = delivery
	}
	return requests, nil
}

func requestFingerprint(userID string, spec protocol.RequestSpec) (string, error) {
	paths := append([]string(nil), spec.Paths...)
	canonical, err := json.Marshal(struct {
		RequesterUserID string   `json:"requester_user_id"`
		OwnerUserID     string   `json:"owner_user_id"`
		Description     string   `json:"description"`
		Reason          string   `json:"reason"`
		SourceRunID     string   `json:"source_run_id"`
		Paths           []string `json:"paths"`
	}{userID, spec.OwnerUserID, spec.Description, spec.Reason, spec.SourceRunID, paths})
	if err != nil {
		return "", fmt.Errorf("計算請求指紋: %w", err)
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:]), nil
}

func nullable(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func requestError(code, messageKey string) error {
	return &protocol.Error{Code: code, MessageKey: messageKey}
}

func newReceipt(kind, actorID, targetID string, detail map[string]string) (protocol.Receipt, error) {
	id, err := protocol.NewID("rcpt")
	if err != nil {
		return protocol.Receipt{}, fmt.Errorf("產生收據識別碼: %w", err)
	}
	if detail == nil {
		detail = map[string]string{}
	}
	payload, err := json.Marshal(detail)
	if err != nil {
		return protocol.Receipt{}, fmt.Errorf("序列化收據內容: %w", err)
	}
	return protocol.Receipt{
		ID:           id,
		ActorKind:    "user",
		ActorUserID:  actorID,
		TargetUserID: targetID,
		Action:       kind,
		TargetRef:    detail["request_id"],
		TS:           time.Now().UTC().Truncate(time.Second),
		DetailJSON:   payload,
	}, nil
}

func insertReceipt(ctx context.Context, tx *sql.Tx, receipt protocol.Receipt) error {
	payload, err := json.Marshal(receipt)
	if err != nil {
		return fmt.Errorf("序列化 sharing 收據: %w", err)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO sharing_access_receipts(
		id, request_id, delivery_id, kind, actor_user_id, target_user_id, ts, payload_json
	) VALUES(?, ?, ?, ?, ?, ?, ?, ?)`,
		receipt.ID, receipt.TargetRef, nil, receipt.Action, receipt.ActorUserID, receipt.TargetUserID,
		receipt.TS.Format(time.RFC3339), string(payload),
	)
	if err != nil {
		return fmt.Errorf("寫入 sharing 收據: %w", err)
	}
	return nil
}

func (r *Requests) publishRequested(ctx context.Context, request protocol.AccessRequest) error {
	payload, err := bus.MarshalPayload(bus.AccessRequestedEvent{
		RequestID: request.ID,
		Requester: request.RequesterUserID,
		Owner:     request.OwnerUserID,
	})
	if err != nil {
		return fmt.Errorf("序列化 access.requested: %w", err)
	}
	event, err := bus.NewEvent(bus.AccessRequested, []string{request.OwnerUserID}, payload)
	if err != nil {
		return fmt.Errorf("建立 access.requested: %w", err)
	}
	if r.events == nil {
		return errors.New("sharing: 事件 client 不可為 nil")
	}
	if err := r.events.Publish(ctx, event); err != nil {
		return fmt.Errorf("發出 access.requested: %w", err)
	}
	return nil
}

func (r *Requests) publishResolved(ctx context.Context, requestID, outcome string, deliveryID *string) error {
	payload, err := bus.MarshalPayload(bus.AccessResolvedEvent{
		RequestID: requestID, Outcome: outcome, DeliveryID: deliveryID,
	})
	if err != nil {
		return fmt.Errorf("序列化 access.resolved: %w", err)
	}
	event, err := bus.NewEvent(bus.AccessResolved, nil, payload)
	if err != nil {
		return fmt.Errorf("建立 access.resolved: %w", err)
	}
	if r.events == nil {
		return errors.New("sharing: 事件 client 不可為 nil")
	}
	if err := r.events.Publish(ctx, event); err != nil {
		return fmt.Errorf("發出 access.resolved: %w", err)
	}
	return nil
}
