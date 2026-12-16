// Package credentials 管理成員訂閱登入、憑證中繼資料與執行材料的取用。
package credentials

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/bus"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/host"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/vault"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

//go:embed schema/*.sql
var schema embed.FS

const (
	kindClaudeSub = "claude_sub"
	ownerUser     = "user"
	ownerOrg      = "org"
	manageCap     = "credential.manage"
	loginTTL      = 10 * time.Minute
)

// Users 提供 identity 的使用者查詢；只在使用者存在且仍可使用時放行。
type Users interface {
	GetUser(ctx context.Context, userID string) (protocol.User, error)
}

// Secrets 保存與讀取訂閱 token；credentials 只持有 vault 代稱，不接觸明文。
type Secrets interface {
	Put(ctx context.Context, kind string, plaintext []byte) (vault.Ref, error)
	Get(ctx context.Context, ref vault.Ref) (vault.Secret, error)
}

// WorkerIdentities 提供成員的 worker 身分（含家目錄）。
// 由使用方在組裝時注入；credentials 不自行拼接家目錄或 socket 路徑。
type WorkerIdentities interface {
	WorkerIdentity(ctx context.Context, userID string) (host.WorkerIdentity, error)
}

// Service 是 credentials 模組的用例入口。
type Service struct {
	db         *store.DB
	users      Users
	secrets    Secrets
	logins     host.Logins
	identities WorkerIdentities
	events     *bus.Client
	flows      *flowRegistry
}

// New 建立 credentials 服務；events 必須是綁定 credentials 的 bus client。
func New(db *store.DB, users Users, secrets Secrets, logins host.Logins, identities WorkerIdentities, events *bus.Client) *Service {
	return &Service{
		db: db, users: users, secrets: secrets, logins: logins,
		identities: identities, events: events, flows: newFlowRegistry(),
	}
}

// Migrations 回傳 credentials 模組自己的 migration set。
func Migrations() store.MigrationSet {
	return store.MigrationSet{Module: "credentials", Layer: 2, FS: schema}
}

// StartSubscriptionLogin 由本人開啟訂閱登入；回傳 worker 產生的授權網址與 10 分鐘期限。
func (s *Service) StartSubscriptionLogin(ctx context.Context, by protocol.Principal, kind string) (protocol.LoginSession, error) {
	user, err := s.self(ctx, by)
	if err != nil {
		return protocol.LoginSession{}, err
	}
	if kind != kindClaudeSub {
		return protocol.LoginSession{}, invalidRequest("kind", "M1 只支援 claude_sub 訂閱登入")
	}
	if user.State != "active" || user.UnixUser == "" || user.UnixUID == 0 {
		return protocol.LoginSession{}, &protocol.Error{Code: "worker_unavailable", MessageKey: "errors.worker_unavailable"}
	}

	identity, err := s.workerIdentity(ctx, user)
	if err != nil {
		return protocol.LoginSession{}, err
	}
	flow, err := s.logins.StartLogin(ctx, identity, kind)
	if err != nil {
		return protocol.LoginSession{}, &protocol.Error{Code: "worker_unavailable", MessageKey: "errors.worker_unavailable"}
	}
	url, err := flow.URL(ctx)
	if err != nil {
		_ = flow.Close()
		return protocol.LoginSession{}, &protocol.Error{Code: "worker_unavailable", MessageKey: "errors.worker_unavailable"}
	}

	id, err := protocol.NewID("login")
	if err != nil {
		_ = flow.Close()
		return protocol.LoginSession{}, err
	}
	session := protocol.LoginSession{
		ID:        id,
		UserID:    user.ID,
		URL:       url,
		State:     "pending",
		ExpiresAt: time.Now().UTC().Add(loginTTL).Truncate(time.Second),
	}
	err = s.db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO credentials_logins(id, owner_user_id, kind, state, expires_at)
			VALUES(?, ?, ?, ?, ?)`,
			session.ID, session.UserID, kind, session.State, formatTime(session.ExpiresAt))
		return err
	})
	if err != nil {
		_ = flow.Close()
		return protocol.LoginSession{}, fmt.Errorf("保存登入工作階段: %w", err)
	}
	s.trackFlow(id, flow)
	return session, nil
}

func (s *Service) workerIdentity(ctx context.Context, user protocol.User) (host.WorkerIdentity, error) {
	if s.identities == nil {
		return host.WorkerIdentity{}, invalidWorkerIdentity()
	}
	identity, err := s.identities.WorkerIdentity(ctx, user.ID)
	if err != nil {
		var protoErr *protocol.Error
		if errors.As(err, &protoErr) && protoErr != nil {
			return host.WorkerIdentity{}, protoErr
		}
		return host.WorkerIdentity{}, invalidWorkerIdentity()
	}
	if identity.UserID != user.ID || identity.Name != user.UnixUser || identity.Home == "" ||
		!filepath.IsAbs(identity.Home) || identity.UID == 0 || identity.UID != user.UnixUID {
		return host.WorkerIdentity{}, invalidWorkerIdentity()
	}
	return identity, nil
}

func invalidWorkerIdentity() error {
	return &protocol.Error{Code: "invalid_request", MessageKey: "errors.invalid_worker_identity"}
}

// List 回傳本人的憑證中繼資料；管理員也不能讀別人的私人憑證。
func (s *Service) List(ctx context.Context, p protocol.Principal) ([]protocol.Credential, error) {
	user, err := s.self(ctx, p)
	if err != nil {
		return nil, err
	}
	return s.byUser(ctx, user.ID)
}

// Available 只回指定使用者的憑證中繼資料，供 engine 規劃使用。
func (s *Service) Available(ctx context.Context, userID string) ([]protocol.Credential, error) {
	if userID == "" {
		return nil, invalidRequest("user_id", "缺少使用者識別碼")
	}
	if _, err := s.users.GetUser(ctx, userID); err != nil {
		return nil, err
	}
	return s.byUser(ctx, userID)
}

func (s *Service) byUser(ctx context.Context, userID string) ([]protocol.Credential, error) {
	rows, err := s.db.Read(ctx).QueryContext(ctx, `
		SELECT id, user_id, kind, label, status FROM credentials_credentials
		WHERE user_id = ? ORDER BY id ASC`, userID)
	if err != nil {
		return nil, fmt.Errorf("查詢憑證: %w", err)
	}
	defer rows.Close()

	items := []protocol.Credential{}
	for rows.Next() {
		var item protocol.Credential
		if err := rows.Scan(&item.ID, &item.UserID, &item.Kind, &item.Label, &item.Status); err != nil {
			return nil, fmt.Errorf("讀取憑證: %w", err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("讀取憑證: %w", err)
	}
	return items, nil
}

// ResolveForRun 只供已確定 owner 的內部執行路徑取用機密，不暴露 HTTP。
func (s *Service) ResolveForRun(ctx context.Context, ownerID, runID, credentialID string) (vault.Secret, error) {
	if ownerID == "" || runID == "" || credentialID == "" {
		return nil, invalidRequest("credential_id", "缺少擁有者、run 或憑證識別碼")
	}
	var ref string
	err := s.db.Read(ctx).QueryRowContext(ctx, `
		SELECT vault_ref FROM credentials_credentials
		WHERE id = ? AND user_id = ? AND owner = ? AND status = 'active'`,
		credentialID, ownerID, ownerUser,
	).Scan(&ref)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, &protocol.Error{Code: "not_found", MessageKey: "errors.not_found"}
	}
	if err != nil {
		return nil, fmt.Errorf("查詢執行憑證: %w", err)
	}
	secret, err := s.secrets.Get(ctx, vault.Ref(ref))
	if err != nil {
		return nil, &protocol.Error{Code: "credential_unavailable", MessageKey: "errors.credential_unavailable"}
	}
	if err := s.markUsed(ctx, ownerID, credentialID); err != nil {
		secret.Zero()
		return nil, err
	}
	return secret, nil
}

// MarkExpired 由引擎在 auth_expired 時呼叫，只更新本人憑證並發出狀態事件。
func (s *Service) MarkExpired(ctx context.Context, ownerID, credentialID string) error {
	if ownerID == "" || credentialID == "" {
		return invalidRequest("credential_id", "缺少擁有者或憑證識別碼")
	}
	changed, status, err := s.updateStatus(ctx, ownerID, credentialID, "expired")
	if err != nil {
		return err
	}
	if !changed {
		return nil
	}
	return publishCredentialStatus(ctx, s.events, ownerID, credentialID, status)
}

func (s *Service) updateStatus(ctx context.Context, ownerID, credentialID, status string) (bool, string, error) {
	now := formatTime(time.Now().UTC())
	changed := false
	err := s.db.Write(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `
			UPDATE credentials_credentials SET status = ?, last_checked_at = ?
			WHERE id = ? AND user_id = ? AND owner = ? AND status <> ?`,
			status, now, credentialID, ownerID, ownerUser, status)
		if err != nil {
			return fmt.Errorf("更新憑證狀態: %w", err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("讀取憑證更新結果: %w", err)
		}
		changed = affected > 0
		return nil
	})
	if err != nil {
		return false, "", err
	}
	if changed {
		return true, status, nil
	}
	var current string
	err = s.db.Read(ctx).QueryRowContext(ctx, `
		SELECT status FROM credentials_credentials WHERE id = ? AND user_id = ? AND owner = ?`,
		credentialID, ownerID, ownerUser,
	).Scan(&current)
	if errors.Is(err, sql.ErrNoRows) {
		return false, "", &protocol.Error{Code: "not_found", MessageKey: "errors.not_found"}
	}
	if err != nil {
		return false, "", fmt.Errorf("查詢憑證狀態: %w", err)
	}
	return false, current, nil
}

func (s *Service) markUsed(ctx context.Context, ownerID, credentialID string) error {
	return s.db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			UPDATE credentials_credentials SET last_used_at = ?
			WHERE id = ? AND user_id = ? AND owner = ?`,
			formatTime(time.Now().UTC()), credentialID, ownerID, ownerUser)
		return err
	})
}

// Receipts 以 ID 游標回傳不可變收據；空陣列代表沒有更多資料。
func (s *Service) Receipts(ctx context.Context, afterID string, limit int) ([]protocol.Receipt, error) {
	if limit <= 0 {
		return []protocol.Receipt{}, nil
	}
	rows, err := s.db.Read(ctx).QueryContext(ctx,
		`SELECT payload_json FROM credentials_receipts WHERE id > ? ORDER BY id ASC LIMIT ?`, afterID, limit)
	if err != nil {
		return nil, fmt.Errorf("查詢 credentials 收據: %w", err)
	}
	defer rows.Close()

	receipts := []protocol.Receipt{}
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, fmt.Errorf("讀取 credentials 收據: %w", err)
		}
		var receipt protocol.Receipt
		if err := json.Unmarshal([]byte(raw), &receipt); err != nil {
			return nil, fmt.Errorf("解析 credentials 收據: %w", err)
		}
		receipts = append(receipts, receipt)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("讀取 credentials 收據: %w", err)
	}
	return receipts, nil
}

func (s *Service) self(ctx context.Context, p protocol.Principal) (protocol.User, error) {
	if p.UserID == "" {
		return protocol.User{}, &protocol.Error{Code: "unauthorized", MessageKey: "errors.unauthorized"}
	}
	user, err := s.users.GetUser(ctx, p.UserID)
	if err != nil {
		return protocol.User{}, err
	}
	if user.State != "active" {
		return protocol.User{}, &protocol.Error{Code: "unauthorized", MessageKey: "errors.unauthorized"}
	}
	return user, nil
}

func publishCredentialStatus(ctx context.Context, events *bus.Client, userID, credentialID, status string) error {
	payload, err := bus.MarshalPayload(bus.CredentialStatusChangedEvent{
		CredentialID: credentialID,
		Owner:        ownerUser,
		Status:       status,
	})
	if err != nil {
		return err
	}
	event, err := bus.NewEvent(bus.CredentialStatusChanged, []string{userID}, payload)
	if err != nil {
		return err
	}
	return events.Publish(ctx, event)
}

func publishCredentialAdded(ctx context.Context, events *bus.Client, userID, credentialID string) error {
	payload, err := bus.MarshalPayload(bus.CredentialAddedEvent{
		CredentialID: credentialID,
		Owner:        ownerUser,
		Status:       "active",
	})
	if err != nil {
		return err
	}
	event, err := bus.NewEvent(bus.CredentialAdded, []string{userID}, payload)
	if err != nil {
		return err
	}
	return events.Publish(ctx, event)
}

func invalidRequest(field, message string) error {
	return &protocol.Error{
		Code:       "invalid_request",
		MessageKey: "errors.invalid_request",
		Detail:     map[string]string{"field": field, "message": message},
	}
}

func formatTime(value time.Time) string {
	return value.UTC().Format(time.RFC3339)
}

func parseTime(value string) (time.Time, error) {
	return time.Parse(time.RFC3339, value)
}

func truncatedLabel(token []byte) string {
	return "Claude 訂閱"
}

func zeroBytes(value []byte) {
	for index := range value {
		value[index] = 0
	}
}
