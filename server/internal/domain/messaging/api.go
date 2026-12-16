// Package messaging 管理房間、訊息序號、固定工作區版本與最終回覆。
package messaging

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/ihsieh31/alca-bots/server/internal/foundation/bus"
	"github.com/ihsieh31/alca-bots/server/internal/foundation/store"
	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

//go:embed schema
var schemaFS embed.FS

// MainBots 只提供查詢使用者主 bot 的能力。
type MainBots interface {
	Main(context.Context, string) (protocol.Bot, error)
}

// Workspaces 只提供查詢 frozen workspace 版本的能力；由 files.Library 實作。
type Workspaces interface {
	Workspace(context.Context, string, string) (protocol.Workspace, error)
}

// EventPublisher 是 messaging 發出事件所需的最小能力；由 bus.Client 實作。
type EventPublisher interface {
	Publish(context.Context, bus.Event) error
}

// workspaceFreezer 是 files.Library 額外提供的能力；CreateRoom 省略版本時用它取得
// 預設空工作區的 frozen version，不把 files 的實作細節帶進 messaging。
type workspaceFreezer interface {
	FreezeWorkspace(context.Context, protocol.Principal, string) (protocol.Workspace, error)
}

var (
	// ErrNotFound 表示資源不存在或呼叫者無權讀取（跨擁有者一律回此錯誤）。
	ErrNotFound = &protocol.Error{Code: "not_found", MessageKey: "errors.not_found"}
	// ErrInvalidRequest 表示請求欄位不合法。
	ErrInvalidRequest = &protocol.Error{Code: "invalid_request", MessageKey: "errors.invalid_request"}
	// ErrConflict 表示相同請求鍵帶著不同內容重送。
	ErrConflict = &protocol.Error{Code: "conflict", MessageKey: "errors.conflict"}
)

const (
	maxPageLimit          = 200
	defaultHistoryLimit   = 50
	defaultInternalLimit  = 200
	defaultEmptyWorkspace = "workspace/empty"
)

// Service 是 messaging 模組的擁有者；所有寫入都經 store.DB.Write 的單一寫入協程。
type Service struct {
	db         *store.DB
	bots       MainBots
	workspaces Workspaces
	events     EventPublisher
}

// New 建立 Service。
func New(db *store.DB, bots MainBots, workspaces Workspaces, events EventPublisher) *Service {
	return &Service{db: db, bots: bots, workspaces: workspaces, events: events}
}

// Migrations 回傳 messaging 模組自己的遷移集合。
func Migrations() store.MigrationSet {
	return store.MigrationSet{Module: "messaging", Layer: 4, FS: schemaFS}
}

type rowQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func normalizeLimit(limit, fallback int) int {
	if limit <= 0 {
		return fallback
	}
	if limit > maxPageLimit {
		return maxPageLimit
	}
	return limit
}

func sha256JSON(value any) (string, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", fmt.Errorf("messaging: 序列化請求內容: %w", err)
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), nil
}

// workspaceVersion 驗證指定版本屬於 owner 且存在；錯誤不把內部原因放進 API。
func (s *Service) workspaceVersion(ctx context.Context, ownerID, version string) (string, error) {
	if version == "" {
		return "", fmt.Errorf("%w: 缺少工作區版本", ErrInvalidRequest)
	}
	if s.workspaces == nil {
		return "", fmt.Errorf("%w: 工作區版本不存在", ErrNotFound)
	}
	workspace, err := s.workspaces.Workspace(ctx, ownerID, version)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		var protoErr *protocol.Error
		if errors.As(err, &protoErr) {
			return "", err
		}
		return "", fmt.Errorf("%w: 工作區版本不存在", ErrNotFound)
	}
	if workspace.Version == "" || (workspace.OwnerUserID != "" && workspace.OwnerUserID != ownerID) {
		return "", fmt.Errorf("%w: 工作區版本不存在", ErrNotFound)
	}
	return workspace.Version, nil
}
