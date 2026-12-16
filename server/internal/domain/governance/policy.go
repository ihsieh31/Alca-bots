// Package governance 管理團隊與個人的政策、用量紀錄與不可變收據。
package governance

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/bus"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

//go:embed schema/*.sql
var schema embed.FS

const (
	orgScope  = "org"
	userScope = "user"
	manageCap = "n.manage"
)

var defaultPolicy = protocol.Policy{
	AllowedSources:    []string{"own_claude_sub"},
	AllowedModels:     []string{"claude-*"},
	MaxConcurrentRuns: 2,
	RunLimits:         protocol.RunLimits{MaxMinutes: 30, MaxToolCalls: 200},
}

// Service 是 governance 模組的用例入口。
type Service struct {
	db     *store.DB
	events *bus.Client
}

// New 建立 governance 服務；events 必須是綁定 governance 的 bus client。
func New(db *store.DB, events *bus.Client) *Service {
	return &Service{db: db, events: events}
}

// Migrations 回傳 governance 擁有的 migration set。
func Migrations() store.MigrationSet {
	return store.MigrationSet{Module: "governance", Layer: 2, FS: schema}
}

// Effective 合併 org 預設與指定使用者的覆寫；每次都讀取最新資料。
func (s *Service) Effective(ctx context.Context, userID string) (protocol.Policy, error) {
	if userID == "" {
		return protocol.Policy{}, invalidRequest("user_id", "缺少使用者識別碼")
	}
	result, err := clonePolicy(defaultPolicy)
	if err != nil {
		return protocol.Policy{}, err
	}
	for _, scope := range []string{orgScope, userScope} {
		id := ""
		if scope == userScope {
			id = userID
		}
		var raw string
		err := s.db.Read(ctx).QueryRowContext(ctx,
			`SELECT json FROM governance_policies WHERE scope = ? AND user_id = ?`, scope, id,
		).Scan(&raw)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			continue
		case err != nil:
			return protocol.Policy{}, fmt.Errorf("查詢 %s 政策: %w", scope, err)
		}
		var patch protocol.PolicyPatch
		if err := json.Unmarshal([]byte(raw), &patch); err != nil {
			return protocol.Policy{}, fmt.Errorf("解析 %s 政策: %w", scope, err)
		}
		result = applyPatch(result, patch)
	}
	return result, nil
}

// SetOrg 更新 org 層政策；提交成功後才發出 policy.changed。
func (s *Service) SetOrg(ctx context.Context, by protocol.Principal, patch protocol.PolicyPatch) error {
	if err := checkAdmin(by); err != nil {
		return err
	}
	if err := validatePatch(patch); err != nil {
		return err
	}
	if err := s.writePolicy(ctx, orgScope, "", by.UserID, patch); err != nil {
		return err
	}
	return s.publishPolicyChanged(ctx, orgScope, "")
}

// SetUser 更新指定使用者的 personal 覆寫；提交成功後才發出 policy.changed。
func (s *Service) SetUser(ctx context.Context, by protocol.Principal, userID string, patch protocol.PolicyPatch) error {
	if err := checkAdmin(by); err != nil {
		return err
	}
	if userID == "" {
		return invalidRequest("user_id", "缺少使用者識別碼")
	}
	if err := validatePatch(patch); err != nil {
		return err
	}
	if err := s.writePolicy(ctx, userScope, userID, by.UserID, patch); err != nil {
		return err
	}
	return s.publishPolicyChanged(ctx, userScope, userID)
}

func checkAdmin(by protocol.Principal) error {
	if !by.Can(manageCap) {
		return &protocol.Error{Code: "forbidden", MessageKey: "errors.forbidden"}
	}
	return nil
}

func validatePatch(patch protocol.PolicyPatch) error {
	if patch.MaxConcurrentRuns != nil && *patch.MaxConcurrentRuns <= 0 {
		return invalidRequest("max_concurrent_runs", "上限必須大於零")
	}
	if patch.RunLimits != nil {
		if patch.RunLimits.MaxMinutes <= 0 {
			return invalidRequest("run_limits.max_minutes", "期限必須大於零")
		}
		if patch.RunLimits.MaxToolCalls <= 0 {
			return invalidRequest("run_limits.max_tool_calls", "工具數上限必須大於零")
		}
	}
	return nil
}

func invalidRequest(field, message string) error {
	return &protocol.Error{
		Code:       "invalid_request",
		MessageKey: "errors.invalid_request",
		Detail:     map[string]string{"field": field, "message": message},
	}
}

func clonePolicy(policy protocol.Policy) (protocol.Policy, error) {
	raw, err := json.Marshal(policy)
	if err != nil {
		return protocol.Policy{}, fmt.Errorf("序列化預設政策: %w", err)
	}
	var cloned protocol.Policy
	if err := json.Unmarshal(raw, &cloned); err != nil {
		return protocol.Policy{}, fmt.Errorf("複製預設政策: %w", err)
	}
	return cloned, nil
}

func applyPatch(base protocol.Policy, patch protocol.PolicyPatch) protocol.Policy {
	if patch.AllowedSources != nil {
		base.AllowedSources = append([]string(nil), (*patch.AllowedSources)...)
	}
	if patch.AllowedModels != nil {
		base.AllowedModels = append([]string(nil), (*patch.AllowedModels)...)
	}
	if patch.MaxConcurrentRuns != nil {
		base.MaxConcurrentRuns = *patch.MaxConcurrentRuns
	}
	if patch.RunLimits != nil {
		base.RunLimits = *patch.RunLimits
	}
	return base
}

func (s *Service) writePolicy(ctx context.Context, scope, userID, updatedBy string, patch protocol.PolicyPatch) error {
	raw, err := json.Marshal(patch)
	if err != nil {
		return fmt.Errorf("序列化政策更新: %w", err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	return s.db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO governance_policies(scope, user_id, json, updated_by, updated_at)
			VALUES(?, ?, ?, ?, ?)
			ON CONFLICT(scope, user_id) DO UPDATE SET
				json = excluded.json, updated_by = excluded.updated_by, updated_at = excluded.updated_at`,
			scope, userID, string(raw), updatedBy, now)
		if err != nil {
			return fmt.Errorf("寫入 %s 政策: %w", scope, err)
		}
		return nil
	})
}

func (s *Service) publishPolicyChanged(ctx context.Context, scope, userID string) error {
	payload, err := bus.MarshalPayload(bus.PolicyChangedEvent{Scope: scope, UserID: userID})
	if err != nil {
		return fmt.Errorf("序列化 policy.changed: %w", err)
	}
	users := []string(nil)
	if scope == userScope {
		users = []string{userID}
	}
	event, err := bus.NewEvent(bus.PolicyChanged, users, payload)
	if err != nil {
		return fmt.Errorf("建立 policy.changed: %w", err)
	}
	if err := s.events.Publish(ctx, event); err != nil {
		return fmt.Errorf("發出 policy.changed: %w", err)
	}
	return nil
}
