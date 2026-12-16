package identity

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/bus"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

const (
	pairCodeTTL       = 10 * time.Minute
	pairCodeDigits    = 6
	pairMaxFailures   = 5
	pairAttemptWindow = 10 * time.Minute
	sessionTTL        = 30 * 24 * time.Hour
)

var (
	// ErrUnauthorized 表示裝置 session 無效、已撤銷、已到期或使用者已停用。
	ErrUnauthorized = &protocol.Error{Code: "unauthorized", MessageKey: "errors.unauthorized"}
	// ErrInvalidPairCode 表示配對碼不存在、已使用或已過期；對外不區分原因。
	ErrInvalidPairCode = &protocol.Error{Code: "unauthorized", MessageKey: "errors.invalid_pair_code"}
	// ErrPairLocked 表示同一來源在時間窗內失敗次數已達上限。
	ErrPairLocked = &protocol.Error{Code: "rate_limited", MessageKey: "errors.rate_limited"}
)

//go:embed schema/002_sessions.sql
var sessionsSchemaFS embed.FS

// UserReader 是 Sessions 取得使用者狀態所需的窄介面，由 Directory 實作。
type UserReader interface {
	GetUser(context.Context, string) (protocol.User, error)
}

// Sessions 管理配對碼、裝置 session 與撤銷；所有寫入都經由 store.DB.Write。
type Sessions struct {
	db        *store.DB
	directory UserReader
	events    *bus.Client
}

// NewSessions 建立 Sessions；directory 與 events 不可為 nil。
func NewSessions(db *store.DB, directory UserReader, events *bus.Client) *Sessions {
	return &Sessions{db: db, directory: directory, events: events}
}

// MigrationsSessions 回傳 identity 的裝置與配對遷移集合。
func MigrationsSessions() store.MigrationSet {
	return store.MigrationSet{Module: "identity", Layer: 2, FS: sessionsSchemaFS}
}

func hashSecret(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func formatTimestamp(t time.Time) string {
	return t.UTC().Truncate(time.Second).Format(time.RFC3339)
}

func parseTimestamp(value string) (time.Time, error) {
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return time.Time{}, fmt.Errorf("解析時間 %q: %w", value, err)
	}
	return parsed.UTC(), nil
}

func invalidRequest(field, message string) error {
	return &protocol.Error{
		Code:       "invalid_request",
		MessageKey: "errors.invalid_request",
		Detail:     map[string]string{"field": field, "message": message},
	}
}

func newPairCode() (string, error) {
	limit := new(big.Int).Exp(big.NewInt(10), big.NewInt(pairCodeDigits), nil)
	value, err := rand.Int(rand.Reader, limit)
	if err != nil {
		return "", fmt.Errorf("產生配對碼: %w", err)
	}
	return fmt.Sprintf("%0*d", pairCodeDigits, value.Int64()), nil
}

func newDeviceToken() (token string, tokenHash string, err error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", "", fmt.Errorf("產生裝置 token: %w", err)
	}
	token = hex.EncodeToString(raw[:])
	return token, hashSecret(token), nil
}

// capabilitiesForRole 依 docs/modules/identity.md 的能力表產生角色能力。
func capabilitiesForRole(role string) []string {
	base := []string{
		"room.read", "room.post", "bot.manage", "task.delegate",
		"team.ask", "files.request", "approval.decide", "grant.decide",
		"visibility.set", "credential.manage", "sandbox.use", "browser.use",
	}
	switch role {
	case "owner":
		return append(base, "admin.read", "admin.manage", "admin.roles")
	case "admin":
		return append(base, "admin.read", "admin.manage")
	default:
		return base
	}
}

type pairCodeRecord struct {
	UserID    string
	Purpose   string
	CreatedBy string
	ExpiresAt time.Time
	Attempts  int
	UsedAt    sql.NullString
}

type pairAttemptState struct {
	failures    int
	lockedUntil time.Time
	expiresAt   time.Time
}

func (s pairAttemptState) locked(now time.Time) bool {
	return !s.lockedUntil.IsZero() && now.Before(s.lockedUntil)
}

type deviceRecord struct {
	ID         string
	UserID     string
	Name       string
	Kind       string
	CreatedAt  time.Time
	LastSeenAt time.Time
	ExpiresAt  time.Time
	RevokedAt  sql.NullString
}

func scanDevice(scanner interface{ Scan(...any) error }) (deviceRecord, error) {
	var rec deviceRecord
	var createdAt, lastSeenAt, expiresAt string
	if err := scanner.Scan(
		&rec.ID, &rec.UserID, &rec.Name, &rec.Kind,
		&createdAt, &lastSeenAt, &expiresAt, &rec.RevokedAt,
	); err != nil {
		return deviceRecord{}, err
	}
	var err error
	if rec.CreatedAt, err = parseTimestamp(createdAt); err != nil {
		return deviceRecord{}, err
	}
	if rec.LastSeenAt, err = parseTimestamp(lastSeenAt); err != nil {
		return deviceRecord{}, err
	}
	if rec.ExpiresAt, err = parseTimestamp(expiresAt); err != nil {
		return deviceRecord{}, err
	}
	return rec, nil
}

func (r deviceRecord) device() (protocol.Device, error) {
	device := protocol.Device{
		ID:        r.ID,
		UserID:    r.UserID,
		Name:      r.Name,
		Kind:      r.Kind,
		CreatedAt: r.CreatedAt,
		ExpiresAt: r.ExpiresAt,
	}
	if r.RevokedAt.Valid {
		revokedAt, err := parseTimestamp(r.RevokedAt.String)
		if err != nil {
			return protocol.Device{}, err
		}
		device.RevokedAt = &revokedAt
	}
	return device, nil
}

// IssuePairCode 產生一次性 6 位數配對碼；資料庫只存雜湊，原始碼只回給呼叫者。
func (s *Sessions) IssuePairCode(ctx context.Context, by protocol.Principal, userID, purpose string) (protocol.Invite, error) {
	if purpose != "invite" && purpose != "add_device" {
		return protocol.Invite{}, invalidRequest("purpose", "配對碼用途必須是 invite 或 add_device")
	}
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return protocol.Invite{}, invalidRequest("user_id", "缺少使用者識別碼")
	}
	switch purpose {
	case "invite":
		if !isAdmin(by) {
			return protocol.Invite{}, ErrForbidden
		}
	case "add_device":
		if by.UserID == "" {
			return protocol.Invite{}, ErrUnauthorized
		}
		if by.UserID != userID && !isAdmin(by) {
			return protocol.Invite{}, ErrForbidden
		}
	}
	user, err := s.directory.GetUser(ctx, userID)
	if err != nil {
		return protocol.Invite{}, err
	}
	if user.State == "disabled" {
		return protocol.Invite{}, fmt.Errorf("%w: 使用者已停用", ErrConflict)
	}

	now := time.Now().UTC().Truncate(time.Second)
	expiresAt := now.Add(pairCodeTTL)
	var code string
	for attempt := 0; attempt < 5; attempt++ {
		generated, err := newPairCode()
		if err != nil {
			return protocol.Invite{}, err
		}
		code = generated
		codeHash := hashSecret(code)
		err = s.db.Write(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx,
				`INSERT INTO identity_pair_codes(code_hash, user_id, purpose, created_by, expires_at, attempts, used_at)
				 VALUES(?, ?, ?, ?, ?, 0, NULL)`,
				codeHash, user.ID, purpose, by.UserID, formatTimestamp(expiresAt),
			)
			if err != nil {
				return fmt.Errorf("寫入配對碼: %w", err)
			}
			return nil
		})
		if err == nil {
			return protocol.Invite{Code: code, ExpiresAt: expiresAt}, nil
		}
		if !strings.Contains(err.Error(), "UNIQUE constraint failed") {
			return protocol.Invite{}, err
		}
	}
	return protocol.Invite{}, fmt.Errorf("產生唯一配對碼失敗: %w", ErrConflict)
}

func (s *Sessions) findPairCode(ctx context.Context, codeHash string) (pairCodeRecord, error) {
	var rec pairCodeRecord
	var expiresAt string
	err := s.db.Read(ctx).QueryRowContext(ctx,
		`SELECT user_id, purpose, created_by, expires_at, attempts, used_at
		 FROM identity_pair_codes WHERE code_hash = ?`, codeHash,
	).Scan(&rec.UserID, &rec.Purpose, &rec.CreatedBy, &expiresAt, &rec.Attempts, &rec.UsedAt)
	if err != nil {
		return pairCodeRecord{}, err
	}
	parsed, err := parseTimestamp(expiresAt)
	if err != nil {
		return pairCodeRecord{}, err
	}
	rec.ExpiresAt = parsed
	return rec, nil
}

func loadPairAttemptsTx(ctx context.Context, tx *sql.Tx, attemptKey string, now time.Time) (pairAttemptState, error) {
	var failures int
	var lockedUntil, expiresAt sql.NullString
	err := tx.QueryRowContext(ctx,
		`SELECT failures, locked_until, expires_at FROM identity_pair_attempts WHERE attempt_key = ?`,
		attemptKey,
	).Scan(&failures, &lockedUntil, &expiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return pairAttemptState{expiresAt: now.Add(pairAttemptWindow)}, nil
	}
	if err != nil {
		return pairAttemptState{}, fmt.Errorf("查詢配對嘗試紀錄: %w", err)
	}
	windowEnd, err := parseTimestamp(expiresAt.String)
	if err != nil {
		return pairAttemptState{}, err
	}
	if !now.Before(windowEnd) {
		return pairAttemptState{expiresAt: now.Add(pairAttemptWindow)}, nil
	}
	state := pairAttemptState{failures: failures, expiresAt: windowEnd}
	if lockedUntil.Valid && lockedUntil.String != "" {
		locked, err := parseTimestamp(lockedUntil.String)
		if err != nil {
			return pairAttemptState{}, err
		}
		state.lockedUntil = locked
	}
	return state, nil
}

func recordPairFailureTx(ctx context.Context, tx *sql.Tx, attemptKey string, state pairAttemptState, now time.Time) error {
	failures := state.failures + 1
	var lockedUntil any
	if failures >= pairMaxFailures {
		lockedUntil = formatTimestamp(state.expiresAt)
	}
	_, err := tx.ExecContext(ctx,
		`INSERT INTO identity_pair_attempts(attempt_key, failures, locked_until, expires_at)
		 VALUES(?, ?, ?, ?)
		 ON CONFLICT(attempt_key) DO UPDATE SET
		   failures = excluded.failures,
		   locked_until = excluded.locked_until,
		   expires_at = excluded.expires_at`,
		attemptKey, failures, lockedUntil, formatTimestamp(state.expiresAt),
	)
	if err != nil {
		return fmt.Errorf("記錄配對失敗次數: %w", err)
	}
	return nil
}

func resetPairAttemptsTx(ctx context.Context, tx *sql.Tx, attemptKey string, now time.Time) error {
	_, err := tx.ExecContext(ctx,
		`INSERT INTO identity_pair_attempts(attempt_key, failures, locked_until, expires_at)
		 VALUES(?, 0, NULL, ?)
		 ON CONFLICT(attempt_key) DO UPDATE SET
		   failures = 0,
		   locked_until = NULL,
		   expires_at = excluded.expires_at`,
		attemptKey, formatTimestamp(now.Add(pairAttemptWindow)),
	)
	if err != nil {
		return fmt.Errorf("重設配對嘗試次數: %w", err)
	}
	return nil
}

// Pair 兌換一次性配對碼並建立裝置 session；碼消耗與裝置建立在同一交易。
func (s *Sessions) Pair(ctx context.Context, code string, device protocol.DeviceInfo, attemptKey string) (protocol.PairResult, error) {
	device.Name = strings.TrimSpace(device.Name)
	if device.Name == "" {
		return protocol.PairResult{}, invalidRequest("name", "裝置名稱不可為空")
	}
	if device.Kind != "mac" && device.Kind != "pwa" {
		return protocol.PairResult{}, invalidRequest("kind", "裝置類型必須是 mac 或 pwa")
	}

	now := time.Now().UTC().Truncate(time.Second)
	codeHash := hashSecret(strings.TrimSpace(code))
	attemptHash := hashSecret(attemptKey)

	candidate, err := s.findPairCode(ctx, codeHash)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return protocol.PairResult{}, fmt.Errorf("查詢配對碼: %w", err)
	}
	hitCode := err == nil
	usable := hitCode && !candidate.UsedAt.Valid && now.Before(candidate.ExpiresAt)
	if usable {
		user, err := s.directory.GetUser(ctx, candidate.UserID)
		if err != nil {
			if !errors.Is(err, ErrNotFound) {
				return protocol.PairResult{}, fmt.Errorf("查詢配對使用者: %w", err)
			}
			usable = false
		} else if user.State != "active" {
			usable = false
		}
	}

	token, tokenHash, err := newDeviceToken()
	if err != nil {
		return protocol.PairResult{}, err
	}
	deviceID, err := protocol.NewID("dev")
	if err != nil {
		return protocol.PairResult{}, err
	}
	sessionExpires := now.Add(sessionTTL)

	const (
		pairInvalid = iota
		pairLocked
		pairSucceeded
	)
	outcome := pairInvalid
	var result protocol.PairResult

	err = s.db.Write(ctx, func(tx *sql.Tx) error {
		attempts, err := loadPairAttemptsTx(ctx, tx, attemptHash, now)
		if err != nil {
			return err
		}
		if attempts.locked(now) {
			outcome = pairLocked
			return nil
		}

		if usable {
			var state string
			err := tx.QueryRowContext(ctx, `SELECT state FROM identity_users WHERE id = ?`, candidate.UserID).Scan(&state)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("確認配對使用者狀態: %w", err)
			}
			if state == "active" {
				res, err := tx.ExecContext(ctx,
					`UPDATE identity_pair_codes SET used_at = ?, attempts = attempts + 1
					 WHERE code_hash = ? AND used_at IS NULL AND expires_at > ?`,
					formatTimestamp(now), codeHash, formatTimestamp(now),
				)
				if err != nil {
					return fmt.Errorf("消耗配對碼: %w", err)
				}
				affected, err := res.RowsAffected()
				if err != nil {
					return err
				}
				if affected == 1 {
					if _, err := tx.ExecContext(ctx,
						`INSERT INTO identity_devices(id, user_id, name, kind, token_hash, ts_node_id, created_at, last_seen_at, expires_at, revoked_at)
						 VALUES(?, ?, ?, ?, ?, NULL, ?, ?, ?, NULL)`,
						deviceID, candidate.UserID, device.Name, device.Kind, tokenHash,
						formatTimestamp(now), formatTimestamp(now), formatTimestamp(sessionExpires),
					); err != nil {
						return fmt.Errorf("建立裝置 session: %w", err)
					}
					receipt, err := newReceipt("device_paired", candidate.UserID, protocol.User{ID: candidate.UserID}, map[string]string{"kind": device.Kind})
					if err != nil {
						return err
					}
					receipt.TargetRef = deviceID
					if err := insertReceipt(ctx, tx, receipt); err != nil {
						return err
					}
					if err := resetPairAttemptsTx(ctx, tx, attemptHash, now); err != nil {
						return err
					}
					outcome = pairSucceeded
					result = protocol.PairResult{
						Session: token,
						Device: protocol.Device{
							ID:        deviceID,
							UserID:    candidate.UserID,
							Name:      device.Name,
							Kind:      device.Kind,
							Current:   true,
							CreatedAt: now,
							ExpiresAt: sessionExpires,
						},
						ExpiresAt: sessionExpires,
					}
					return nil
				}
			}
		}

		if hitCode {
			if _, err := tx.ExecContext(ctx,
				`UPDATE identity_pair_codes SET attempts = attempts + 1 WHERE code_hash = ?`, codeHash,
			); err != nil {
				return fmt.Errorf("記錄配對碼嘗試次數: %w", err)
			}
		}
		if err := recordPairFailureTx(ctx, tx, attemptHash, attempts, now); err != nil {
			return err
		}
		outcome = pairInvalid
		return nil
	})
	if err != nil {
		return protocol.PairResult{}, err
	}
	switch outcome {
	case pairLocked:
		return protocol.PairResult{}, ErrPairLocked
	case pairInvalid:
		return protocol.PairResult{}, ErrInvalidPairCode
	}
	if err := s.publishDevicePaired(ctx, result.Device.UserID, result.Device.ID); err != nil {
		return protocol.PairResult{}, err
	}
	return result, nil
}

func (s *Sessions) findDeviceByTokenHash(ctx context.Context, tokenHash string) (deviceRecord, error) {
	return scanDevice(s.db.Read(ctx).QueryRowContext(ctx,
		`SELECT id, user_id, name, kind, created_at, last_seen_at, expires_at, revoked_at
		 FROM identity_devices WHERE token_hash = ?`, tokenHash,
	))
}

// AuthenticateDevice 以裝置 token 取得 Principal；每次查詢都確認使用者仍為 active。
func (s *Sessions) AuthenticateDevice(ctx context.Context, token string) (protocol.Principal, error) {
	if strings.TrimSpace(token) == "" {
		return protocol.Principal{}, ErrUnauthorized
	}
	rec, err := s.findDeviceByTokenHash(ctx, hashSecret(token))
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.Principal{}, ErrUnauthorized
	}
	if err != nil {
		return protocol.Principal{}, fmt.Errorf("查詢裝置 session: %w", err)
	}
	now := time.Now().UTC()
	if rec.RevokedAt.Valid || !now.Before(rec.ExpiresAt) {
		return protocol.Principal{}, ErrUnauthorized
	}
	user, err := s.directory.GetUser(ctx, rec.UserID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return protocol.Principal{}, ErrUnauthorized
		}
		return protocol.Principal{}, fmt.Errorf("查詢 session 使用者: %w", err)
	}
	if user.State != "active" {
		if user.State == "disabled" {
			if err := s.revokeForDisabled(ctx, rec.ID, rec.UserID, now); err != nil {
				return protocol.Principal{}, fmt.Errorf("%w: %w", ErrUnauthorized, err)
			}
		}
		return protocol.Principal{}, ErrUnauthorized
	}
	return protocol.Principal{
		UserID:       user.ID,
		DeviceID:     rec.ID,
		Role:         user.Role,
		Capabilities: capabilitiesForRole(user.Role),
	}, nil
}

func (s *Sessions) revokeForDisabled(ctx context.Context, deviceID, userID string, now time.Time) error {
	newlyRevoked := false
	err := s.db.Write(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			`UPDATE identity_devices SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL`,
			formatTimestamp(now), deviceID,
		)
		if err != nil {
			return fmt.Errorf("補寫停用裝置撤銷列: %w", err)
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if affected == 0 {
			return nil
		}
		receipt, err := newReceipt("device_revoked", ServicePrincipal("control").UserID, protocol.User{ID: userID}, map[string]string{"reason": "user_disabled"})
		if err != nil {
			return err
		}
		receipt.TargetRef = deviceID
		if err := insertReceipt(ctx, tx, receipt); err != nil {
			return err
		}
		newlyRevoked = true
		return nil
	})
	if err != nil {
		return err
	}
	if !newlyRevoked {
		return nil
	}
	return s.publishDeviceRevoked(ctx, userID, deviceID)
}

// ListDevices 列出呼叫者自己的裝置，並標出目前 session 所屬的裝置。
func (s *Sessions) ListDevices(ctx context.Context, p protocol.Principal) ([]protocol.Device, error) {
	if p.UserID == "" {
		return nil, ErrUnauthorized
	}
	rows, err := s.db.Read(ctx).QueryContext(ctx,
		`SELECT id, user_id, name, kind, created_at, last_seen_at, expires_at, revoked_at
		 FROM identity_devices WHERE user_id = ? ORDER BY created_at ASC, id ASC`, p.UserID,
	)
	if err != nil {
		return nil, fmt.Errorf("查詢裝置列表: %w", err)
	}
	defer rows.Close()
	devices := []protocol.Device{}
	for rows.Next() {
		rec, err := scanDevice(rows)
		if err != nil {
			return nil, fmt.Errorf("讀取裝置: %w", err)
		}
		device, err := rec.device()
		if err != nil {
			return nil, err
		}
		device.Current = p.DeviceID != "" && device.ID == p.DeviceID
		devices = append(devices, device)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("讀取裝置列表: %w", err)
	}
	return devices, nil
}

// RevokeDevice 撤銷自己的裝置；admin 只能撤銷 member 的裝置，且不讀取其資料。
func (s *Sessions) RevokeDevice(ctx context.Context, by protocol.Principal, deviceID string) error {
	if by.UserID == "" {
		return ErrUnauthorized
	}
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" {
		return invalidRequest("device_id", "缺少裝置識別碼")
	}
	now := time.Now().UTC().Truncate(time.Second)
	var ownerID string
	newlyRevoked := false
	err := s.db.Write(ctx, func(tx *sql.Tx) error {
		var userID, role string
		var revokedAt sql.NullString
		err := tx.QueryRowContext(ctx,
			`SELECT d.user_id, d.revoked_at, u.role
			 FROM identity_devices d JOIN identity_users u ON u.id = d.user_id
			 WHERE d.id = ?`, deviceID,
		).Scan(&userID, &revokedAt, &role)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("查詢裝置: %w", err)
		}
		if userID != by.UserID && !(isAdmin(by) && role == "member") {
			return ErrNotFound
		}
		ownerID = userID
		if revokedAt.Valid {
			return nil
		}
		res, err := tx.ExecContext(ctx,
			`UPDATE identity_devices SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL`,
			formatTimestamp(now), deviceID,
		)
		if err != nil {
			return fmt.Errorf("撤銷裝置: %w", err)
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if affected == 0 {
			return nil
		}
		receipt, err := newReceipt("device_revoked", by.UserID, protocol.User{ID: userID}, nil)
		if err != nil {
			return err
		}
		receipt.TargetRef = deviceID
		if err := insertReceipt(ctx, tx, receipt); err != nil {
			return err
		}
		newlyRevoked = true
		return nil
	})
	if err != nil {
		return err
	}
	if !newlyRevoked {
		return nil
	}
	return s.publishDeviceRevoked(ctx, ownerID, deviceID)
}

func (s *Sessions) publishDevicePaired(ctx context.Context, userID, deviceID string) error {
	payload, err := bus.MarshalPayload(bus.DevicePairedEvent{UserID: userID, DeviceID: deviceID})
	if err != nil {
		return fmt.Errorf("序列化 device.paired: %w", err)
	}
	event, err := bus.NewEvent(bus.DevicePaired, []string{userID}, payload)
	if err != nil {
		return fmt.Errorf("建立 device.paired: %w", err)
	}
	if err := s.events.Publish(ctx, event); err != nil {
		return fmt.Errorf("發出 device.paired: %w", err)
	}
	return nil
}

func (s *Sessions) publishDeviceRevoked(ctx context.Context, userID, deviceID string) error {
	payload, err := bus.MarshalPayload(bus.DeviceRevokedEvent{UserID: userID, DeviceID: deviceID})
	if err != nil {
		return fmt.Errorf("序列化 device.revoked: %w", err)
	}
	event, err := bus.NewEvent(bus.DeviceRevoked, []string{userID}, payload)
	if err != nil {
		return fmt.Errorf("建立 device.revoked: %w", err)
	}
	if err := s.events.Publish(ctx, event); err != nil {
		return fmt.Errorf("發出 device.revoked: %w", err)
	}
	return nil
}
