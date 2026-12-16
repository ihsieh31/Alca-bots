// Package contextpack 為每次執行組裝完整且不可變的輸入。
package contextpack

import (
	"context"
	"embed"
	"errors"
	"io"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

//go:embed templates
var templatesFS embed.FS

var (
	// ErrNotFound 表示觸發訊息、bot 或工作區版本不存在。
	ErrNotFound = &protocol.Error{Code: "not_found", MessageKey: "errors.not_found"}
	// ErrInputTooLarge 表示觸發訊息或歷史超過可組裝的上限。
	ErrInputTooLarge = &protocol.Error{Code: "input_too_large", MessageKey: "errors.input_too_large"}
	// ErrNotAvailable 表示此模式尚未啟用。
	ErrNotAvailable = &protocol.Error{Code: "not_available", MessageKey: "errors.not_available"}
)

const (
	historyTokenBudget = 8 * 1024
	memoryByteLimit    = 8 * 1024
	normalMode         = "normal"
	claudeInstruction  = "CLAUDE.md"
	agentsInstruction  = "AGENTS.md"
)

// Bots 只提供 contextpack 需要的 bot 查詢能力。
type Bots interface {
	Get(context.Context, string, string) (protocol.Bot, error)
	ReadPersona(context.Context, string, string) (string, error)
}

// Messages 只提供 contextpack 需要的訊息歷史查詢能力。
type Messages interface {
	HistoryThrough(context.Context, string, string, int64, int) ([]protocol.Message, error)
}

// Library 只提供 contextpack 需要的唯讀工作區與 bot 檔案能力。
type Library interface {
	Workspace(context.Context, string, string) (protocol.Workspace, error)
	ReadBotFile(context.Context, string, string, string) ([]byte, error)
	Open(context.Context, protocol.Principal, string, string) (io.ReadCloser, error)
}

// Policies 只提供 contextpack 需要的政策查詢能力。
type Policies interface {
	Effective(context.Context, string) (protocol.Policy, error)
}

// ToolCatalog 提供寫入指令檔的工具目錄；M1 注入空目錄。
type ToolCatalog interface {
	Catalog(context.Context, string, string) (string, error)
}

// BuildInput 是一次執行所需的完整輸入座標。
type BuildInput struct {
	OwnerUserID      string
	RunID            string
	BotID            string
	RoomID           string
	TriggerMessageID string
	WorkspaceVersion string
	TriggerSeq       int64
}

// Builder 組裝每次執行的不可變 Snapshot；本身不擁有資料表。
type Builder struct {
	bots      Bots
	messages  Messages
	library   Library
	policies  Policies
	catalog   ToolCatalog
	teamText  string
	principal protocol.Principal
}

// New 建立 Builder；teamText 由 cmd 從固定 _team/TEAM.md 讀入。
func New(b Bots, m Messages, f Library, g Policies, catalog ToolCatalog, teamText string) *Builder {
	return &Builder{
		bots:      b,
		messages:  m,
		library:   f,
		policies:  g,
		catalog:   catalog,
		teamText:  teamText,
		principal: protocol.Principal{UserID: "contextpack"},
	}
}

func isMissing(err error) bool {
	if errors.Is(err, ErrNotFound) {
		return true
	}
	var protocolError *protocol.Error
	return errors.As(err, &protocolError) && protocolError.Code == "not_found"
}
