package credentials

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/host"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

const (
	loginPending = "pending"
	loginDone    = "done"
	loginError   = "error"
)

type flowRegistry struct {
	mu    sync.Mutex
	flows map[string]host.LoginFlow
}

func newFlowRegistry() *flowRegistry {
	return &flowRegistry{flows: map[string]host.LoginFlow{}}
}

func (r *flowRegistry) add(id string, flow host.LoginFlow) {
	r.mu.Lock()
	r.flows[id] = flow
	r.mu.Unlock()
}

func (r *flowRegistry) take(id string) host.LoginFlow {
	r.mu.Lock()
	flow := r.flows[id]
	delete(r.flows, id)
	r.mu.Unlock()
	return flow
}

func (r *flowRegistry) closeAll() {
	r.mu.Lock()
	flows := r.flows
	r.flows = map[string]host.LoginFlow{}
	r.mu.Unlock()
	for _, flow := range flows {
		_ = flow.Close()
	}
}

func (s *Service) trackFlow(id string, flow host.LoginFlow) {
	if s.flows != nil {
		s.flows.add(id, flow)
	}
}

func (s *Service) takeFlow(id string) host.LoginFlow {
	if s.flows == nil {
		return nil
	}
	return s.flows.take(id)
}

// Recover 在啟動時把Process尚未完成的登入標為 error，避免假裝續接舊 PTY。
func (s *Service) Recover(ctx context.Context) error {
	if s.flows != nil {
		s.flows.closeAll()
	}
	return s.db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			UPDATE credentials_logins SET state = ?
			WHERE state = ?`, loginError, loginPending)
		return err
	})
}

// CompleteSubscriptionLogin 只讓本人貼回授權碼；worker 取得 token 後才寫入 vault 並提交憑證。
func (s *Service) CompleteSubscriptionLogin(ctx context.Context, by protocol.Principal, sessionID, code string) error {
	user, err := s.self(ctx, by)
	if err != nil {
		return err
	}
	if sessionID == "" || code == "" {
		return invalidRequest("code", "缺少登入工作階段或授權碼")
	}

	var ownerID, kind, state string
	var expiresRaw string
	err = s.db.Read(ctx).QueryRowContext(ctx, `
		SELECT owner_user_id, kind, state, expires_at FROM credentials_logins WHERE id = ?`,
		sessionID,
	).Scan(&ownerID, &kind, &state, &expiresRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return &protocol.Error{Code: "not_found", MessageKey: "errors.not_found"}
	}
	if err != nil {
		return fmt.Errorf("查詢登入工作階段: %w", err)
	}
	if ownerID != user.ID {
		return &protocol.Error{Code: "not_found", MessageKey: "errors.not_found"}
	}
	if state != loginPending {
		return &protocol.Error{Code: "conflict", MessageKey: "errors.login_already_completed"}
	}
	expiresAt, err := parseTime(expiresRaw)
	if err != nil {
		return fmt.Errorf("解析登入期限: %w", err)
	}
	if !time.Now().UTC().Before(expiresAt) {
		if err := s.failLogin(ctx, sessionID); err != nil {
			return err
		}
		return &protocol.Error{Code: "conflict", MessageKey: "errors.login_expired"}
	}

	flow := s.takeFlow(sessionID)
	if flow == nil {
		if err := s.failLogin(ctx, sessionID); err != nil {
			return err
		}
		return &protocol.Error{Code: "worker_unavailable", MessageKey: "errors.worker_unavailable"}
	}
	defer func() { _ = flow.Close() }()

	token, err := flow.Complete(ctx, code)
	if err != nil || len(token) == 0 {
		if err := s.failLogin(ctx, sessionID); err != nil {
			return err
		}
		return &protocol.Error{Code: "invalid_request", MessageKey: "errors.login_failed"}
	}
	defer zeroBytes(token)

	ref, err := s.secrets.Put(ctx, kind, token)
	if err != nil {
		if err := s.failLogin(ctx, sessionID); err != nil {
			return err
		}
		return fmt.Errorf("保存訂閱憑證: %w", err)
	}

	credentialID, err := protocol.NewID("cred")
	if err != nil {
		return err
	}
	receiptID, err := protocol.NewID("rcpt")
	if err != nil {
		return err
	}
	now := time.Now().UTC().Truncate(time.Second)
	receipt := protocol.Receipt{
		ID:           receiptID,
		ActorKind:    "user",
		ActorUserID:  user.ID,
		TargetUserID: user.ID,
		Action:       "credential.added",
		TargetRef:    credentialID,
		TS:           now,
		DetailJSON:   json.RawMessage(`{}`),
	}
	receiptJSON, err := json.Marshal(receipt)
	if err != nil {
		return fmt.Errorf("序列化憑證收據: %w", err)
	}

	err = s.db.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO credentials_credentials(
				id, owner, user_id, kind, label, vault_ref, status, created_at
			) VALUES(?, ?, ?, ?, ?, ?, 'active', ?)`,
			credentialID, ownerUser, user.ID, kind, truncatedLabel(token), string(ref), formatTime(now),
		); err != nil {
			return fmt.Errorf("寫入憑證: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO credentials_receipts(id, target_user_id, payload_json) VALUES(?, ?, ?)`,
			receipt.ID, receipt.TargetUserID, string(receiptJSON),
		); err != nil {
			return fmt.Errorf("寫入憑證收據: %w", err)
		}
		result, err := tx.ExecContext(ctx, `
			UPDATE credentials_logins SET state = ?, credential_id = ?
			WHERE id = ? AND state = ?`,
			loginDone, credentialID, sessionID, loginPending,
		)
		if err != nil {
			return fmt.Errorf("更新登入結果: %w", err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("讀取登入更新結果: %w", err)
		}
		if affected != 1 {
			return &protocol.Error{Code: "conflict", MessageKey: "errors.login_already_completed"}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return publishCredentialAdded(ctx, s.events, user.ID, credentialID)
}

func (s *Service) failLogin(ctx context.Context, sessionID string) error {
	return s.db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			UPDATE credentials_logins SET state = ? WHERE id = ? AND state = ?`,
			loginError, sessionID, loginPending,
		)
		return err
	})
}
