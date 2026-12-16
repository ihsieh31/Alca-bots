// Package identity 管理使用者、角色、停用意圖與服務 principal。
package identity

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/bus"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/host"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

//go:embed schema
var schemaFS embed.FS

const serviceControlID = "svc_control"

var (
	// ErrOwnerExists 表示 bootstrap 已經建立過擁有者。
	ErrOwnerExists = errors.New("擁有者已存在")
	// ErrConflict 表示相同冪等鍵帶著不同內容重送。
	ErrConflict = errors.New("請求衝突")
	// ErrNotFound 表示查不到指定資源。
	ErrNotFound = errors.New("找不到使用者")
	// ErrForbidden 表示呼叫者沒有執行該操作的角色。
	ErrForbidden = errors.New("角色權限不足")
)

// MainBotEnsurer 讓 identity 在帳號可用前同步準備主 bot 與其檔案。
type MainBotEnsurer interface {
	EnsureMain(ctx context.Context, ownerID string) (protocol.Bot, error)
}

// Directory 是 identity 模組的擁有者；所有寫入都經由 store.DB.Write。
type Directory struct {
	db       *store.DB
	accounts host.Accounts
	events   *bus.Client
	bots     MainBotEnsurer
}

// NewDirectory 建立 Directory；accounts 與 events 不可為 nil。
func NewDirectory(db *store.DB, accounts host.Accounts, events *bus.Client, bots MainBotEnsurer) *Directory {
	return &Directory{db: db, accounts: accounts, events: events, bots: bots}
}

// Migrations 回傳 identity 模組自己的遷移集合。
func Migrations() store.MigrationSet {
	return store.MigrationSet{Module: "identity", Layer: 2, FS: schemaFS}
}

// ServicePrincipal 只接受已驗本機 control 的 bootstrap kind。
func ServicePrincipal(kind string) protocol.Principal {
	if kind != "control" {
		return protocol.Principal{}
	}
	return protocol.Principal{UserID: serviceControlID, Role: "service", Capabilities: []string{"admin.manage", "admin.roles"}}
}

type userRecord struct {
	ID             string
	Name           string
	DisplayName    string
	Role           string
	UnixUser       string
	UnixUID        sql.NullInt64
	State          string
	CreatedAt      string
	DisabledAt     sql.NullString
	ClientID       string
	CreatedBy      string
	RequestHash    string
	DisablePending bool
}

func hasReceipt(ctx context.Context, tx *sql.Tx, userID, action string) (bool, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT payload_json FROM identity_receipts WHERE target_user_id = ?`, userID,
	)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var payload string
		if err := rows.Scan(&payload); err != nil {
			return false, err
		}
		receipt, err := decodeReceipt(payload)
		if err != nil {
			return false, err
		}
		if receipt.Action == action {
			return true, nil
		}
	}
	return false, rows.Err()
}

func insertUserRowTx(ctx context.Context, tx *sql.Tx, record userRecord, hash string) error {
	var unixUID any
	if record.UnixUID.Valid {
		unixUID = record.UnixUID.Int64
	}
	var disabledAt any
	if record.DisabledAt.Valid {
		disabledAt = record.DisabledAt.String
	}
	pending := 0
	if record.DisablePending {
		pending = 1
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO identity_users(`+selectUserColumns+`) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		record.ID, record.Name, record.DisplayName, record.Role, record.UnixUser, unixUID,
		record.State, record.CreatedAt, disabledAt, record.ClientID, record.CreatedBy, hash, pending,
	)
	return err
}

func (record userRecord) user() (protocol.User, error) {
	createdAt, err := time.Parse(time.RFC3339, record.CreatedAt)
	if err != nil {
		return protocol.User{}, fmt.Errorf("解析 %s 的建立時間: %w", record.ID, err)
	}
	user := protocol.User{
		ID:          record.ID,
		Name:        record.Name,
		DisplayName: record.DisplayName,
		Role:        record.Role,
		UnixUser:    record.UnixUser,
		State:       record.State,
		CreatedAt:   createdAt.UTC(),
	}
	if record.UnixUID.Valid {
		user.UnixUID = uint32(record.UnixUID.Int64)
	}
	if record.DisabledAt.Valid {
		disabledAt, err := time.Parse(time.RFC3339, record.DisabledAt.String)
		if err != nil {
			return protocol.User{}, fmt.Errorf("解析 %s 的停用時間: %w", record.ID, err)
		}
		utc := disabledAt.UTC()
		user.DisabledAt = &utc
	}
	return user, nil
}

const selectUserColumns = `id, name, display_name, role, unix_user, unix_uid, state, created_at, disabled_at, client_id, created_by, request_hash, disable_pending`

func scanUser(scanner interface{ Scan(...any) error }) (userRecord, error) {
	var record userRecord
	var pending int
	err := scanner.Scan(
		&record.ID, &record.Name, &record.DisplayName, &record.Role, &record.UnixUser,
		&record.UnixUID, &record.State, &record.CreatedAt, &record.DisabledAt,
		&record.ClientID, &record.CreatedBy, &record.RequestHash, &pending,
	)
	if err != nil {
		return userRecord{}, err
	}
	record.DisablePending = pending != 0
	return record, nil
}

func getUserTx(ctx context.Context, tx *sql.Tx, userID string) (userRecord, error) {
	record, err := scanUser(tx.QueryRowContext(ctx,
		`SELECT `+selectUserColumns+` FROM identity_users WHERE id = ?`, userID,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return userRecord{}, ErrNotFound
	}
	return record, err
}

func getUserDB(ctx context.Context, db *store.DB, userID string) (userRecord, error) {
	record, err := scanUser(db.Read(ctx).QueryRowContext(ctx,
		`SELECT `+selectUserColumns+` FROM identity_users WHERE id = ?`, userID,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return userRecord{}, ErrNotFound
	}
	return record, err
}

func hashRequest(spec protocol.UserSpec, actorID string) string {
	payload := strings.Join([]string{spec.ClientID, spec.Name, spec.DisplayName, spec.Role, actorID}, "\x00")
	sum := sha256.Sum256([]byte(payload))
	return hex.EncodeToString(sum[:])
}

func requestID(clientID string) string {
	sum := sha256.Sum256([]byte(clientID))
	return "usr_" + hex.EncodeToString(sum[:16])
}

func isAdmin(principal protocol.Principal) bool {
	return principal.Role == "admin" || principal.Role == "service" ||
		(principal.Role != "" && principal.Can("admin.manage")) ||
		(principal.Role != "" && principal.Can("admin.roles"))
}

func isOwnerRole(principal protocol.Principal) bool {
	return principal.Role == "owner" || (principal.Role != "" && principal.Can("admin.roles"))
}

func authorize(principal protocol.Principal, ownerRequired bool) error {
	if ownerRequired {
		if !isOwnerRole(principal) {
			return ErrForbidden
		}
		return nil
	}
	if isAdmin(principal) {
		return nil
	}
	return ErrForbidden
}

func publishUserCreated(ctx context.Context, d *Directory, user protocol.User) error {
	payload, err := bus.MarshalPayload(bus.UserCreatedEvent{UserID: user.ID, UnixUser: user.UnixUser})
	if err != nil {
		return err
	}
	event, err := bus.NewEvent(bus.UserCreated, []string{user.ID}, payload)
	if err != nil {
		return err
	}
	return d.events.Publish(ctx, event)
}

func publishUserDisabled(ctx context.Context, d *Directory, user protocol.User) error {
	payload, err := bus.MarshalPayload(bus.UserDisabledEvent{UserID: user.ID})
	if err != nil {
		return err
	}
	event, err := bus.NewEvent(bus.UserDisabled, []string{user.ID}, payload)
	if err != nil {
		return err
	}
	return d.events.Publish(ctx, event)
}

// CreateOwner 從已授權的 control bootstrap 建立唯一的擁有者。
func (d *Directory) CreateOwner(ctx context.Context, spec protocol.UserSpec) (protocol.User, error) {
	if err := authorize(ServicePrincipal("control"), true); err != nil {
		return protocol.User{}, err
	}
	if spec.Role != "" && spec.Role != "owner" {
		return protocol.User{}, ErrForbidden
	}
	spec.Role = "owner"
	if strings.TrimSpace(spec.Name) == "" || strings.TrimSpace(spec.DisplayName) == "" || strings.TrimSpace(spec.ClientID) == "" {
		return protocol.User{}, fmt.Errorf("%w: 擁有者欄位不完整", ErrConflict)
	}
	actor := ServicePrincipal("control")
	hash := hashRequest(spec, actor.UserID)
	id := requestID(spec.ClientID)

	var created protocol.User
	var published bool
	var provisioned bool
	err := d.db.Write(ctx, func(tx *sql.Tx) error {
		var existingHash string
		err := tx.QueryRowContext(ctx,
			`SELECT request_hash FROM identity_users WHERE client_id = ?`, spec.ClientID,
		).Scan(&existingHash)
		switch {
		case err == nil:
			if existingHash != hash {
				return ErrConflict
			}
			record, err := getUserTx(ctx, tx, id)
			if err != nil {
				return err
			}
			created, err = record.user()
			published, err = hasReceipt(ctx, tx, created.ID, "user_created")
			return err
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		var owners int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM identity_users WHERE role = 'owner'`).Scan(&owners); err != nil {
			return err
		}
		if owners > 0 {
			return ErrOwnerExists
		}

		record := userRecord{
			ID:          id,
			Name:        spec.Name,
			DisplayName: spec.DisplayName,
			Role:        "owner",
			UnixUser:    spec.Name,
			State:       "provisioning",
			CreatedAt:   time.Now().UTC().Truncate(time.Second).Format(time.RFC3339),
			ClientID:    spec.ClientID,
			CreatedBy:   actor.UserID,
		}
		if err := insertUserRowTx(ctx, tx, record, hash); err != nil {
			return err
		}
		created, err = record.user()
		if err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return protocol.User{}, err
	}

	if created.State == "provisioning" {
		provisioned = true
		active, err := d.provision(ctx, created)
		if err != nil {
			return protocol.User{}, err
		}
		created = active
	}
	if published {
		return created, nil
	}
	if !provisioned {
		if err := publishUserCreated(ctx, d, created); err != nil {
			return protocol.User{}, err
		}
	}
	if err := d.ensureMainBot(ctx, created); err != nil {
		return protocol.User{}, err
	}
	return created, nil
}

func (d *Directory) ensureMainBot(ctx context.Context, user protocol.User) error {
	if d.bots == nil {
		return nil
	}
	if _, err := d.bots.EnsureMain(ctx, user.ID); err != nil {
		return fmt.Errorf("建立 %s 的主 bot: %w", user.ID, err)
	}
	return nil
}

func (d *Directory) provision(ctx context.Context, user protocol.User) (protocol.User, error) {
	unix, err := d.accounts.CreateUser(ctx, user.Name)
	if err != nil {
		return protocol.User{}, fmt.Errorf("建立 %s 的 OS 帳號: %w", user.ID, err)
	}
	var active protocol.User
	var published bool
	err = d.db.Write(ctx, func(tx *sql.Tx) error {
		current, err := getUserTx(ctx, tx, user.ID)
		if err != nil {
			return err
		}
		if current.State == "active" {
			active, err = current.user()
			return err
		}
		result, err := tx.ExecContext(ctx,
			`UPDATE identity_users SET state = 'active', unix_user = ?, unix_uid = ? WHERE id = ? AND state = 'provisioning'`,
			unix.Name, int64(unix.UID), user.ID,
		)
		if err != nil {
			return fmt.Errorf("啟用 %s: %w", user.ID, err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if affected == 0 {
			return ErrConflict
		}
		record, err := getUserTx(ctx, tx, user.ID)
		if err != nil {
			return err
		}
		active, err = record.user()
		if err != nil {
			return err
		}
		actor := ServicePrincipal("control")
		receipt, err := newReceipt("user_created", actor.UserID, active, map[string]string{"unix_uid": fmt.Sprint(active.UnixUID)})
		if err != nil {
			return err
		}
		if err := insertReceipt(ctx, tx, receipt); err != nil {
			return err
		}
		published = true
		return nil
	})
	if err != nil {
		return protocol.User{}, err
	}
	if published {
		if err := publishUserCreated(ctx, d, active); err != nil {
			return protocol.User{}, err
		}
	}
	return active, nil
}

// CreateUser 由 owner 或 admin 建立 member；admin 不能任命管理員。
func (d *Directory) CreateUser(ctx context.Context, by protocol.Principal, spec protocol.UserSpec) (protocol.User, error) {
	if err := authorize(by, false); err != nil {
		return protocol.User{}, err
	}
	if spec.Role == "" {
		spec.Role = "member"
	}
	if spec.Role != "member" {
		return protocol.User{}, ErrForbidden
	}
	if strings.TrimSpace(spec.Name) == "" || strings.TrimSpace(spec.DisplayName) == "" || strings.TrimSpace(spec.ClientID) == "" {
		return protocol.User{}, fmt.Errorf("%w: 使用者欄位不完整", ErrConflict)
	}
	hash := hashRequest(spec, by.UserID)
	id := requestID(spec.ClientID)

	var created protocol.User
	var published bool
	err := d.db.Write(ctx, func(tx *sql.Tx) error {
		var existingHash string
		err := tx.QueryRowContext(ctx,
			`SELECT request_hash FROM identity_users WHERE client_id = ?`, spec.ClientID,
		).Scan(&existingHash)
		switch {
		case err == nil:
			if existingHash != hash {
				return ErrConflict
			}
			record, err := getUserTx(ctx, tx, id)
			if err != nil {
				return err
			}
			created, err = record.user()
			published, err = hasReceipt(ctx, tx, created.ID, "user_created")
			return err
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		record := userRecord{
			ID:          id,
			Name:        spec.Name,
			DisplayName: spec.DisplayName,
			Role:        spec.Role,
			UnixUser:    spec.Name,
			State:       "provisioning",
			CreatedAt:   time.Now().UTC().Truncate(time.Second).Format(time.RFC3339),
			ClientID:    spec.ClientID,
			CreatedBy:   by.UserID,
		}
		if err := insertUserRowTx(ctx, tx, record, hash); err != nil {
			return err
		}
		created, err = record.user()
		return err
	})
	if err != nil {
		return protocol.User{}, err
	}
	if created.State == "provisioning" {
		active, err := d.provision(ctx, created)
		if err != nil {
			return protocol.User{}, err
		}
		created = active
	}
	if published {
		return created, nil
	}
	if err := publishUserCreated(ctx, d, created); err != nil {
		return protocol.User{}, err
	}
	if err := d.ensureMainBot(ctx, created); err != nil {
		return protocol.User{}, err
	}
	return created, nil
}

// SetRole 只讓 owner 任命 admin；member 不能改任何人的角色。
func (d *Directory) SetRole(ctx context.Context, by protocol.Principal, userID, role string) error {
	if !isOwnerRole(by) {
		return ErrForbidden
	}
	if role != "admin" && role != "member" {
		return ErrForbidden
	}
	var target protocol.User
	err := d.db.Write(ctx, func(tx *sql.Tx) error {
		record, err := getUserTx(ctx, tx, userID)
		if err != nil {
			return err
		}
		if record.Role == "owner" {
			return ErrForbidden
		}
		if _, err := tx.ExecContext(ctx, `UPDATE identity_users SET role = ? WHERE id = ?`, role, userID); err != nil {
			return err
		}
		actorRecord, err := getUserTx(ctx, tx, by.UserID)
		if err != nil {
			return err
		}
		actor, err := actorRecord.user()
		if err != nil {
			return err
		}
		target, err = record.user()
		if err != nil {
			return err
		}
		receipt, err := newReceipt("role_changed", actor.ID, target, map[string]string{"role": role})
		if err != nil {
			return err
		}
		return insertReceipt(ctx, tx, receipt)
	})
	return err
}

// DisableUser 只寫停用意圖與收據；真正停用 OS 帳號留給 FinishDisable。
func (d *Directory) DisableUser(ctx context.Context, by protocol.Principal, userID string) error {
	if err := authorize(by, false); err != nil {
		return ErrForbidden
	}
	var target protocol.User
	err := d.db.Write(ctx, func(tx *sql.Tx) error {
		record, err := getUserTx(ctx, tx, userID)
		if err != nil {
			return err
		}
		if record.Role == "owner" {
			return ErrForbidden
		}
		if record.State == "disabled" {
			target, err = record.user()
			return err
		}
		now := time.Now().UTC().Truncate(time.Second).Format(time.RFC3339)
		if _, err := tx.ExecContext(ctx,
			`UPDATE identity_users SET state = 'disabled', disabled_at = ?, disable_pending = 1 WHERE id = ?`,
			now, userID,
		); err != nil {
			return err
		}
		updated, err := getUserTx(ctx, tx, userID)
		if err != nil {
			return err
		}
		target, err = updated.user()
		if err != nil {
			return err
		}
		actorID := by.UserID
		if actorID == "" {
			actorID = ServicePrincipal("control").UserID
		}
		actorRecord, err := getUserTx(ctx, tx, actorID)
		if err != nil {
			if !errors.Is(err, ErrNotFound) {
				return err
			}
			actorID = ServicePrincipal("control").UserID
		}
		_ = actorRecord
		receipt, err := newReceipt("disable_intent", actorID, target, nil)
		if err != nil {
			return err
		}
		return insertReceipt(ctx, tx, receipt)
	})
	if err != nil {
		return err
	}
	return publishUserDisabled(ctx, d, target)
}

// FinishDisable 在 orchestrator 收完該人的 run 後才呼叫 helper。
func (d *Directory) FinishDisable(ctx context.Context, userID string) error {
	record, err := getUserDB(ctx, d.db, userID)
	if err != nil {
		return err
	}
	if record.State != "disabled" || !record.DisablePending {
		return nil
	}
	if err := d.accounts.DisableUser(ctx, record.UnixUser); err != nil {
		return fmt.Errorf("停用 %s 的 OS 帳號: %w", userID, err)
	}
	return d.db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE identity_users SET disable_pending = 0 WHERE id = ?`, userID)
		return err
	})
}

// GetUser 回傳指定使用者；不存在回 ErrNotFound。
func (d *Directory) GetUser(ctx context.Context, userID string) (protocol.User, error) {
	record, err := getUserDB(ctx, d.db, userID)
	if err != nil {
		return protocol.User{}, err
	}
	return record.user()
}

// Owner 回傳唯一的擁有者。
func (d *Directory) Owner(ctx context.Context) (protocol.User, error) {
	record, err := scanUser(d.db.Read(ctx).QueryRowContext(ctx,
		`SELECT `+selectUserColumns+` FROM identity_users WHERE role = 'owner'`,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.User{}, ErrNotFound
	}
	if err != nil {
		return protocol.User{}, err
	}
	return record.user()
}

// Principal 從本模組的資料再次授權，只回 active 使用者的 principal。
func (d *Directory) Principal(ctx context.Context, userID string) (protocol.Principal, error) {
	record, err := getUserDB(ctx, d.db, userID)
	if err != nil {
		return protocol.Principal{}, err
	}
	if record.State != "active" {
		return protocol.Principal{}, ErrForbidden
	}
	return protocol.Principal{
		UserID:       record.ID,
		Role:         record.Role,
		Capabilities: capabilitiesForRole(record.Role),
	}, nil
}

// PendingDisables 回傳仍需FinishDisable的使用者。
func (d *Directory) PendingDisables(ctx context.Context) ([]protocol.User, error) {
	rows, err := d.db.Read(ctx).QueryContext(ctx,
		`SELECT `+selectUserColumns+` FROM identity_users WHERE state = 'disabled' AND disable_pending = 1 ORDER BY id ASC`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	users := []protocol.User{}
	for rows.Next() {
		record, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		user, err := record.user()
		if err != nil {
			return nil, err
		}
		users = append(users, user)
	}
	return users, rows.Err()
}

// ListUsers 只讓管理角色列出全部使用者；一般成員回空權限錯誤。
func (d *Directory) ListUsers(ctx context.Context, by protocol.Principal) ([]protocol.User, error) {
	if err := authorize(by, false); err != nil {
		return nil, err
	}
	rows, err := d.db.Read(ctx).QueryContext(ctx,
		`SELECT `+selectUserColumns+` FROM identity_users ORDER BY created_at ASC, id ASC`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	users := []protocol.User{}
	for rows.Next() {
		record, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		user, err := record.user()
		if err != nil {
			return nil, err
		}
		users = append(users, user)
	}
	return users, rows.Err()
}

// UserByUnixUID 供 worker socket 對端 uid 驗證；只接受 active 使用者。
func (d *Directory) UserByUnixUID(ctx context.Context, uid uint32) (protocol.User, error) {
	record, err := scanUser(d.db.Read(ctx).QueryRowContext(ctx,
		`SELECT `+selectUserColumns+` FROM identity_users WHERE unix_uid = ? AND state = 'active'`, int64(uid),
	))
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.User{}, ErrNotFound
	}
	if err != nil {
		return protocol.User{}, err
	}
	return record.user()
}

// ActiveUsers 回傳所有 active 使用者。
func (d *Directory) ActiveUsers(ctx context.Context) ([]protocol.User, error) {
	rows, err := d.db.Read(ctx).QueryContext(ctx,
		`SELECT `+selectUserColumns+` FROM identity_users WHERE state = 'active' ORDER BY id ASC`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	users := []protocol.User{}
	for rows.Next() {
		record, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		user, err := record.user()
		if err != nil {
			return nil, err
		}
		users = append(users, user)
	}
	return users, rows.Err()
}

// Recover 重做中斷的 provisioning，但不碰 disable_pending，避免提前停止 worker。
func (d *Directory) Recover(ctx context.Context) error {
	rows, err := d.db.Read(ctx).QueryContext(ctx,
		`SELECT `+selectUserColumns+` FROM identity_users WHERE state = 'provisioning' ORDER BY id ASC`,
	)
	if err != nil {
		return err
	}
	var pending []protocol.User
	for rows.Next() {
		record, err := scanUser(rows)
		if err != nil {
			rows.Close()
			return err
		}
		user, err := record.user()
		if err != nil {
			rows.Close()
			return err
		}
		pending = append(pending, user)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, user := range pending {
		active, err := d.provision(ctx, user)
		if err != nil {
			return err
		}
		if err := publishUserCreated(ctx, d, active); err != nil {
			return err
		}
		if err := d.ensureMainBot(ctx, active); err != nil {
			return err
		}
	}
	return nil
}
